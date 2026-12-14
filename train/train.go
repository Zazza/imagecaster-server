package train

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"imagecaster-server/faceswap"
	"imagecaster-server/fsutil"
)

const (
	defaultSteps = 2000
	statusFile   = "status.json"
	datasetDir   = "dataset"
	jobTTL       = 7 * 24 * time.Hour
)

const (
	statusQueued    = "queued"
	statusRunning   = "running"
	statusCompleted = "completed"
	statusFailed    = "failed"
	statusCancelled = "cancelled"
	statusLost      = "lost"
	statusPaused    = "paused"
)

type Config struct {
	Python     string
	ToolkitDir string
	JobsDir    string
	LoraDir    string
	Steps      int

	// Дефолтные пути установки ai-toolkit: применяются, только когда
	// ручная секция train пуста (train_wire.go кладёт их из cfg.DataDir).
	DefaultPython     string
	DefaultToolkitDir string

	ModelsDir      string
	TextEncoderDir string
	VAEDir         string
	TrainDir       string
	PrevDir        string
}

type RunSpec struct {
	WorkDir    string
	ConfigPath string
	DatasetDir string
	OutputPath string
	LogPath    string
	LocalPath  string
	Steps      int
}

type Runner interface {
	Run(ctx context.Context, spec RunSpec, progress func(step, steps int)) error
}

type Leaser func(ctx context.Context, client string) (release func(), err error)

type Progress struct {
	Step  int `json:"step"`
	Steps int `json:"steps"`
}

type JobError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Job struct {
	ID             string     `json:"id"`
	Client         string     `json:"client"`
	ClientRef      string     `json:"client_ref"`
	Name           string     `json:"name"`
	Trigger        string     `json:"trigger"`
	Gender         string     `json:"gender"`
	Base           string     `json:"base"`
	DisplayName    string     `json:"display_name,omitempty"`
	DisplayReplace bool       `json:"display_replace,omitempty"`
	Photos         int        `json:"photos"`
	Mode           string     `json:"mode,omitempty"`
	Steps          int        `json:"steps,omitempty"`
	PhotosAt       *time.Time `json:"photos_at,omitempty"`
	Identity       string     `json:"identity,omitempty"`
	Status         string     `json:"status"`
	Progress       Progress   `json:"progress"`
	Error          *JobError  `json:"error"`
	CreatedAt      *time.Time `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

func (j *Job) active() bool {
	return j.Status == statusQueued || j.Status == statusRunning
}

func (j *Job) holdsName() bool {
	return j.active() || j.Status == statusPaused
}

type Person struct {
	Name        string     `json:"name"`
	Trigger     string     `json:"trigger"`
	Gender      string     `json:"gender"`
	Base        string     `json:"base"`
	DisplayName string     `json:"display_name,omitempty"`
	Lora        string     `json:"lora"`
	Steps       int        `json:"steps"`
	CreatedAt   *time.Time `json:"created_at"`
	Identity    bool       `json:"identity"`
	Mode        string     `json:"mode,omitempty"`
	Rounds      int        `json:"rounds"`
	PhotosAt    *time.Time `json:"photos_at,omitempty"`
	Previous    bool       `json:"previous"`
}

type personFile struct {
	Person
	Identity *faceswap.Identity `json:"identity,omitempty"`
}

func (pf personFile) public() Person {
	p := pf.Person
	p.Identity = pf.Identity != nil
	return p
}

type IdentityBuilder interface {
	Available() bool
	FromImages(ctx context.Context, paths []string) (faceswap.Identity, error)
}

type Manager struct {
	cfg   Config
	run   Runner
	exec  CommandRunner
	lease Leaser
	ident IdentityBuilder

	mu        sync.Mutex
	idle      *sync.Cond
	jobs      map[string]*Job
	busy      bool
	cancelCur context.CancelCauseFunc
	cancelReq bool
	curID     string

	wake   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

var (
	errCancelled = errors.New("cancelled")
	errPaused    = errors.New("paused")
	errLeaseLost = errors.New("gpu lease lost")
)

func New(cfg Config, run Runner, lease Leaser) (*Manager, error) {
	if cfg.Steps <= 0 {
		cfg.Steps = defaultSteps
	}
	if cfg.JobsDir == "" {
		return nil, errors.New("train: jobs dir is not set")
	}
	if err := os.MkdirAll(cfg.JobsDir, 0o700); err != nil {
		return nil, fmt.Errorf("train: %w", err)
	}
	if err := os.Chmod(cfg.JobsDir, 0o700); err != nil {
		return nil, fmt.Errorf("train: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:    cfg,
		run:    run,
		exec:   execCommandRunner{},
		lease:  lease,
		jobs:   map[string]*Job{},
		wake:   make(chan struct{}, 1),
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	m.idle = sync.NewCond(&m.mu)
	m.restore()
	go m.worker()
	return m, nil
}

// DefaultPythonFor — venv-python установки по умолчанию: <data>/train/venv-<goos>.
func DefaultPythonFor(dataDir, goos string) string {
	venv := filepath.Join(dataDir, "train", "venv-"+goos)
	if goos == "windows" {
		return filepath.Join(venv, "Scripts", "python.exe")
	}
	return filepath.Join(venv, "bin", "python")
}

// DefaultToolkitFor — репозиторий ai-toolkit по умолчанию: <data>/train/ai-toolkit-<goos>.
func DefaultToolkitFor(dataDir, goos string) string {
	return filepath.Join(dataDir, "train", "ai-toolkit-"+goos)
}

// effectivePython/effectiveToolkit разрешают пути лениво на каждый вызов:
// ручная секция train приоритетна, иначе дефолт установки инсталлятора.
func (m *Manager) effectivePython() string {
	if m.cfg.Python != "" {
		return m.cfg.Python
	}
	return m.cfg.DefaultPython
}

func (m *Manager) effectiveToolkit() string {
	if m.cfg.ToolkitDir != "" {
		return m.cfg.ToolkitDir
	}
	return m.cfg.DefaultToolkitDir
}

func (m *Manager) Available() bool {
	if m.cfg.LoraDir == "" {
		return false
	}
	python := m.effectivePython()
	toolkit := m.effectiveToolkit()
	if python == "" || toolkit == "" {
		return false
	}
	if st, err := os.Stat(python); err != nil || st.IsDir() {
		return false
	}
	st, err := os.Stat(filepath.Join(toolkit, "run.py"))
	return err == nil && !st.IsDir()
}

func (m *Manager) Close() {
	m.cancel()
	<-m.done
}

func (m *Manager) Wait() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.busy || m.hasQueuedLocked() {
		m.idle.Wait()
	}
}

func (m *Manager) CancelRunning() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancelCur != nil {
		m.cancelCur(errLeaseLost)
	}
}

func (m *Manager) hasQueuedLocked() bool {
	for _, j := range m.jobs {
		if j.Status == statusQueued {
			return true
		}
	}
	return false
}

func (m *Manager) jobDir(id string) string {
	return filepath.Join(m.cfg.JobsDir, id)
}

func (m *Manager) restore() {
	entries, err := os.ReadDir(m.cfg.JobsDir)
	if err != nil {
		log.Printf("[train] read jobs dir: %v", err)
		return
	}
	now := time.Now()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(m.cfg.JobsDir, e.Name())
		data, err := os.ReadFile(filepath.Join(dir, statusFile))
		if err != nil {
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				log.Printf("[train] remove broken job dir %s: %v", dir, rmErr)
			}
			continue
		}
		var j Job
		if err := json.Unmarshal(data, &j); err != nil || j.ID != e.Name() {
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				log.Printf("[train] remove broken job dir %s: %v", dir, rmErr)
			}
			continue
		}
		if j.Base == "" {
			j.Base = baseZImage
		}
		if j.holdsName() {
			j.Status = statusPaused
			j.Error = nil
			j.FinishedAt = nil
			if legacy := legacyMode(j.Mode); legacy != j.Mode {
				log.Printf("[train] job %s: mode %q is gone, resumes as %q", j.ID, j.Mode, legacy)
				j.Mode, j.Steps, j.Progress = legacy, 0, Progress{}
			}
		}
		if j.FinishedAt != nil && now.Sub(*j.FinishedAt) > jobTTL {
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("[train] remove old job %s: %v", j.ID, err)
			}
			continue
		}
		if j.Status != statusPaused {
			m.removeJobFiles(j.ID)
		}
		m.jobs[j.ID] = &j
		m.persist(&j)
	}
}

func (m *Manager) persist(j *Job) {
	data, err := json.Marshal(j)
	if err != nil {
		log.Printf("[train] encode job %s: %v", j.ID, err)
		return
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(m.jobDir(j.ID), statusFile), data, 0o644); err != nil {
		log.Printf("[train] save job %s: %v", j.ID, err)
	}
}

func (m *Manager) removeJobFiles(id string) {
	dir := m.jobDir(id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == statusFile || e.Name() == "train.log" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			log.Printf("[train] remove %s/%s: %v", id, e.Name(), err)
		}
	}
}

func (m *Manager) snapshot(j *Job) Job {
	c := *j
	if j.Error != nil {
		e := *j.Error
		c.Error = &e
	}
	return c
}

func (m *Manager) get(id string) (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return m.snapshot(j), true
}

func (m *Manager) list(client string) []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Job{}
	for _, j := range m.jobs {
		if client != "" && j.Client != client {
			continue
		}
		out = append(out, m.snapshot(j))
	}
	sort.Slice(out, func(a, b int) bool {
		ta, tb := out[a].CreatedAt, out[b].CreatedAt
		if ta == nil || tb == nil || ta.Equal(*tb) {
			return out[a].ID < out[b].ID
		}
		return ta.Before(*tb)
	})
	return out
}

func (m *Manager) cancelJob(id string) (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	switch {
	case m.curID == id && m.cancelCur != nil:
		m.cancelReq = true
		m.cancelCur(errCancelled)
	case j.Status == statusQueued || j.Status == statusPaused:
		now := time.Now()
		j.Status = statusCancelled
		j.FinishedAt = &now
		m.removeJobFiles(id)
		m.persist(j)
		m.idle.Broadcast()
	}
	return m.snapshot(j), true
}

func (m *Manager) pauseJob(id string) (Job, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, "", false
	}
	switch {
	case j.Status == statusPaused:
	case m.curID == id && m.cancelCur != nil && j.Status == statusRunning:
		m.cancelCur(errPaused)
	default:
		return m.snapshot(j), "not_running", true
	}
	return m.snapshot(j), "", true
}

func (m *Manager) resumeJob(id string) (Job, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, "", false
	}
	switch j.Status {
	case statusPaused:
		j.Status = statusQueued
		j.Error = nil
		m.persist(j)
		m.notify()
	case statusQueued, statusRunning:
	default:
		return m.snapshot(j), "not_paused", true
	}
	return m.snapshot(j), "", true
}

func (m *Manager) worker() {
	defer close(m.done)
	for {
		j := m.nextQueued()
		if j == nil {
			select {
			case <-m.ctx.Done():
				return
			case <-m.wake:
				continue
			}
		}
		m.execute(j)
		if m.ctx.Err() != nil {
			return
		}
	}
}

func (m *Manager) notify() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) nextQueued() *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	var next *Job
	for _, j := range m.jobs {
		if j.Status != statusQueued {
			continue
		}
		if next == nil || j.CreatedAt.Before(*next.CreatedAt) || (j.CreatedAt.Equal(*next.CreatedAt) && j.ID < next.ID) {
			next = j
		}
	}
	if next != nil {
		m.busy = true
	}
	return next
}

func (m *Manager) execute(j *Job) {
	ctx, cancel := context.WithCancelCause(m.ctx)
	defer cancel(nil)

	m.mu.Lock()
	if j.Status != statusQueued {
		m.busy = false
		m.idle.Broadcast()
		m.mu.Unlock()
		return
	}
	id := j.ID
	m.curID = id
	m.cancelCur = cancel
	m.mu.Unlock()

	err := m.train(ctx, j)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.curID = ""
	m.cancelCur = nil
	m.busy = false
	cause := context.Cause(ctx)
	cancelReq := m.cancelReq
	m.cancelReq = false
	if err != nil && !cancelReq && (errors.Is(cause, errPaused) || m.ctx.Err() != nil) {
		j.Status = statusPaused
		j.FinishedAt = nil
		m.persist(j)
		m.idle.Broadcast()
		return
	}
	end := time.Now()
	j.FinishedAt = &end
	switch {
	case err == nil:
		j.Status = statusCompleted
		j.Progress.Step = j.Progress.Steps
	case cancelReq || errors.Is(cause, errCancelled):
		j.Status = statusCancelled
	case errors.Is(cause, errLeaseLost):
		j.Status = statusFailed
		j.Error = &JobError{Code: "gpu_lease_lost", Message: errLeaseLost.Error()}
	default:
		j.Status = statusFailed
		j.Error = &JobError{Code: codeOf(err), Message: err.Error()}
	}
	m.removeJobFiles(id)
	m.persist(j)
	m.idle.Broadcast()
}

type codedError struct {
	code string
	err  error
}

func (e *codedError) Error() string { return e.err.Error() }
func (e *codedError) Unwrap() error { return e.err }

func codeOf(err error) string {
	var ce *codedError
	if errors.As(err, &ce) {
		return ce.code
	}
	return "train_failed"
}

func (m *Manager) train(ctx context.Context, j *Job) error {
	dir := m.jobDir(j.ID)
	spec := RunSpec{
		WorkDir:    dir,
		ConfigPath: filepath.Join(dir, "config.yaml"),
		DatasetDir: filepath.Join(dir, datasetDir),
		OutputPath: filepath.Join(dir, "output", j.Name, j.Name+".safetensors"),
		LogPath:    filepath.Join(dir, "train.log"),
		LocalPath:  filepath.Join(dir, "local.json"),
		Steps:      m.jobSteps(j),
	}
	if err := m.prepareBase(j.Base, spec, j.Name, j.Trigger); err != nil {
		return err
	}
	ident, err := m.buildIdentity(ctx, j, spec.DatasetDir)
	if err != nil {
		return err
	}
	if m.lease != nil {
		release, err := m.lease(ctx, "lora-train")
		if err != nil {
			return &codedError{code: "gpu_unavailable", err: err}
		}
		defer release()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	now := time.Now()
	j.Status = statusRunning
	j.StartedAt = &now
	j.Progress = Progress{Step: j.Progress.Step, Steps: spec.Steps}
	m.persist(j)
	m.mu.Unlock()
	err = m.run.Run(ctx, spec, func(step, steps int) {
		m.mu.Lock()
		j.Progress = Progress{Step: step, Steps: steps}
		m.mu.Unlock()
	})
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := os.Stat(spec.OutputPath); err != nil {
		return &codedError{code: "no_output", err: errors.New("trainer finished without a LoRA file")}
	}
	if err := m.installPerson(j, spec.OutputPath, ident); err != nil {
		return err
	}
	m.remapQwenLora(ctx, j)
	return nil
}

func (m *Manager) installPerson(j *Job, output string, ident *faceswap.Identity) error {
	dst := filepath.Join(m.cfg.LoraDir, j.Name+".safetensors")
	if err := os.MkdirAll(m.cfg.LoraDir, 0o755); err != nil {
		return &codedError{code: "install_failed", err: err}
	}
	var old *personFile
	staged, hadLora := false, false
	if replacesPerson(j.Mode) {
		hadLora = fsutil.FileExists(dst)
		if pf, err := readPersonFile(m.personPath(j.Name)); err == nil {
			old = &pf
		}
		if hadLora {
			if err := m.stagePrev(j.Name); err != nil {
				m.dropPending(j.Name)
				return &codedError{code: "install_failed", err: err}
			}
			staged = true
		}
	}
	if err := copyFile(output, dst+".tmp"); err != nil {
		os.Remove(dst + ".tmp")
		m.dropPending(j.Name)
		return &codedError{code: "install_failed", err: err}
	}
	if err := fsutil.Rename(dst+".tmp", dst); err != nil {
		if rmErr := os.Remove(dst + ".tmp"); rmErr != nil {
			log.Printf("[train] remove %s.tmp: %v", dst, rmErr)
		}
		m.dropPending(j.Name)
		return &codedError{code: "install_failed", err: err}
	}
	now := time.Now()
	display := j.DisplayName
	if old != nil {
		display = old.DisplayName
	} else if display != "" {
		m.mu.Lock()
		holder := m.displayHolderLocked(display, j.Base, j.Name)
		if holder != "" && j.DisplayReplace {
			if err := m.clearDisplayLocked(holder); err != nil {
				log.Printf("[train] %s: clear display name of %s: %v", j.Name, holder, err)
			} else {
				holder = ""
			}
		}
		m.mu.Unlock()
		if holder != "" {
			log.Printf("[train] %s: display name %q is taken by %s, not set", j.Name, display, holder)
			display = ""
		}
	}
	p := personFile{Person: Person{Name: j.Name, Trigger: j.Trigger, Gender: j.Gender, Base: j.Base, DisplayName: display, Lora: j.Name, Steps: m.jobSteps(j), CreatedAt: &now, PhotosAt: j.CreatedAt}, Identity: ident}
	if j.PhotosAt != nil {
		p.PhotosAt = j.PhotosAt
	}
	if ident == nil && old != nil {
		p.Identity = old.Identity
	}
	p.Mode = modeFull
	data, err := json.MarshalIndent(p, "", "  ")
	if err == nil {
		err = fsutil.WriteFileAtomic(m.personPath(j.Name), data, 0o644)
	}
	if err != nil {
		if staged {
			if rbErr := m.restoreFromPending(j.Name); rbErr != nil {
				log.Printf("[train] %s: restore previous version: %v", j.Name, rbErr)
			}
			m.dropPending(j.Name)
		} else if replacesPerson(j.Mode) && !hadLora {
			if rmErr := os.Remove(dst); rmErr != nil {
				log.Printf("[train] remove %s: %v", dst, rmErr)
			}
		}
		return &codedError{code: "install_failed", err: err}
	}
	if staged {
		if err := m.commitPrev(j.Name); err != nil {
			log.Printf("[train] %s: keep previous version: %v", j.Name, err)
			m.dropPending(j.Name)
		}
	}
	return nil
}

func (m *Manager) personPath(name string) string {
	return filepath.Join(m.cfg.LoraDir, name+".person.json")
}

func (m *Manager) people() []Person {
	out := []Person{}
	matches, err := filepath.Glob(filepath.Join(m.cfg.LoraDir, "*.person.json"))
	if err != nil {
		return out
	}
	for _, path := range matches {
		pf, err := readPersonFile(path)
		if err != nil || pf.Name == "" {
			continue
		}
		p := pf.public()
		if p.Base == "" {
			p.Base = baseZImage
		}
		if !fsutil.FileExists(filepath.Join(m.cfg.LoraDir, p.Lora+".safetensors")) {
			p.Lora = ""
		}
		p.Previous = m.hasPrev(p.Name)
		out = append(out, p)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func (m *Manager) nameTakenLocked(name string) bool {
	for _, j := range m.jobs {
		if j.Name == name && j.holdsName() {
			return true
		}
	}
	if _, err := os.Stat(m.personPath(name)); err == nil {
		return true
	}
	return loraExists(m.cfg.LoraDir, name)
}

var loraExts = map[string]bool{".gguf": true, ".pt": true, ".pth": true, ".safetensors": true, ".ckpt": true, ".sft": true}

func loraExists(dir, name string) bool {
	found := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return nil
		}
		ext := filepath.Ext(d.Name())
		if !d.IsDir() && loraExts[strings.ToLower(ext)] && strings.EqualFold(strings.TrimSuffix(d.Name(), ext), name) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		log.Printf("[train] scan lora dir: %v", err)
	}
	return found
}

func (m *Manager) deletePerson(name string) (int, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.Name == name && j.holdsName() {
			return 409, "busy"
		}
	}
	if _, err := os.Stat(m.personPath(name)); err != nil {
		return 404, "not_found"
	}
	for _, p := range []string{filepath.Join(m.cfg.LoraDir, name+".safetensors"), m.personPath(name)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 500, "delete_failed"
		}
	}
	if err := m.removePrev(name); err != nil {
		log.Printf("[train] delete previous %s: %v", name, err)
	}
	return 200, ""
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "t" + hex.EncodeToString(b), nil
}

func (m *Manager) renamePerson(from, to string) (Person, int, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := readPersonFile(m.personPath(from))
	if errors.Is(err, os.ErrNotExist) {
		return Person{}, 404, "not_found"
	}
	if err != nil {
		return Person{}, 500, "internal"
	}
	if p.Lora == "" {
		p.Lora = from
	}
	hasLora := p.Lora == from && fsutil.FileExists(filepath.Join(m.cfg.LoraDir, p.Lora+".safetensors"))
	if from == to {
		if !hasLora {
			p.Lora = ""
		}
		return p.public(), 200, ""
	}
	for _, j := range m.jobs {
		if j.Name == from && j.holdsName() {
			return Person{}, 409, "busy"
		}
	}
	if m.nameTakenLocked(to) {
		return Person{}, 409, "name_taken"
	}
	if d, ok := m.displayFoldLocked(to); ok && !strings.EqualFold(d, p.DisplayName) {
		return Person{}, 409, "name_taken"
	}
	oldLora := filepath.Join(m.cfg.LoraDir, p.Lora+".safetensors")
	newLora := filepath.Join(m.cfg.LoraDir, to+".safetensors")
	if hasLora {
		if err := fsutil.Rename(oldLora, newLora); err != nil {
			log.Printf("[train] rename %s: %v", oldLora, err)
			return Person{}, 500, "rename_failed"
		}
	}
	p.Name, p.Lora = to, to
	if !hasLora {
		p.Lora = ""
	}
	out, err := json.MarshalIndent(p, "", "  ")
	if err == nil {
		err = fsutil.WriteFileAtomic(m.personPath(to), out, 0o644)
	}
	if err != nil {
		log.Printf("[train] write %s: %v", m.personPath(to), err)
		if hasLora {
			if rbErr := fsutil.Rename(newLora, oldLora); rbErr != nil {
				log.Printf("[train] rename back %s: %v", newLora, rbErr)
			}
		}
		return Person{}, 500, "rename_failed"
	}
	if err := os.Remove(m.personPath(from)); err != nil {
		log.Printf("[train] remove %s: %v", m.personPath(from), err)
	}
	m.renamePrev(from, to)
	out2 := p.public()
	out2.Previous = m.hasPrev(to)
	return out2, 200, ""
}

func readPersonFile(path string) (personFile, error) {
	var pf personFile
	data, err := os.ReadFile(path)
	if err != nil {
		return pf, err
	}
	var raw struct {
		Person
		Identity json.RawMessage `json:"identity"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return pf, err
	}
	pf.Person = raw.Person
	if len(raw.Identity) > 0 && raw.Identity[0] == '{' {
		pf.Identity = &faceswap.Identity{}
		if err := json.Unmarshal(raw.Identity, pf.Identity); err != nil {
			return pf, err
		}
	}
	return pf, nil
}

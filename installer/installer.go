package installer

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"imagecaster-server/config"
	"imagecaster-server/fsutil"
	"imagecaster-server/process"
)

type InstallStatus struct {
	Key        string `json:"key"`
	Installed  bool   `json:"installed"`
	Installing bool   `json:"installing"`
	Progress   string `json:"progress"`
	Error      string `json:"error,omitempty"`
	Version    string `json:"version,omitempty"`
}

type Installer struct {
	config           *config.Config
	mu               sync.RWMutex
	statuses         map[string]*InstallStatus
	logs             map[string]*process.RingBuffer
	installMu        map[string]*sync.Mutex
	ReleaseArtifacts func() ([]Artifact, error)
	LlamaArtifacts   func() ([]Artifact, error)
	AitkArtifacts    func() ([]Artifact, error)
	FreeBytes        func(dir string) (uint64, error)
	AitkExec         func(ctx context.Context, name string, args []string, env []string) error
	OnProgress       func(key, progress string)
	ctx              context.Context
	cancel           context.CancelFunc
	running          sync.RWMutex
}

var _ process.Installer = (*Installer)(nil)

func (inst *Installer) resolveTarget(target string) string {
	if filepath.IsAbs(target) {
		return target
	}
	return filepath.Join(inst.config.DataDir, target)
}

func NewInstaller(cfg *config.Config) *Installer {
	inst := &Installer{
		config:    cfg,
		statuses:  make(map[string]*InstallStatus),
		logs:      make(map[string]*process.RingBuffer),
		installMu: make(map[string]*sync.Mutex),
	}
	inst.ctx, inst.cancel = context.WithCancel(context.Background())
	inst.MigrateEngineDirs()

	for key, bc := range cfg.Backends {
		if bc.Install.Method != "" && key == cfg.ActiveSD {
			s := &InstallStatus{Key: key}
			s.Installed = inst.checkInstalled(bc.Install) && fsutil.FileExists(bc.Binary)
			if s.Installed {
				s.Version = bc.Install.Version
			}
			inst.statuses[key] = s
			inst.logs[key] = process.NewRingBuffer(process.RingBufferSize)
		}
	}

	for key, pc := range cfg.Processes {
		if pc.Install.Method != "" {
			if _, exists := inst.statuses[key]; exists {
				continue
			}
			if inst.isBackendProcess(key) && inst.getConfig(cfg.ActiveSD) != nil {
				continue
			}
			if key == config.AitkProcessKey && !aitkSeedsHere() {
				continue
			}
			s := &InstallStatus{Key: key}
			s.Installed = inst.checkInstalled(pc.Install)
			if s.Installed {
				s.Version = pc.Install.Version
			}
			inst.statuses[key] = s
			inst.logs[key] = process.NewRingBuffer(process.RingBufferSize)
		}
	}

	return inst
}

// aitkSeedsHere — карточка ai-toolkit появляется в мастере только на
// поддерживаемой платформе с NVIDIA; без GPU мастер остаётся чистым.
func aitkSeedsHere() bool {
	return config.AitkSupported(runtime.GOOS, runtime.GOARCH) && probeGPUKind() == GPUNvidia
}

func (inst *Installer) IsInstalled(key string) bool {
	inst.mu.RLock()
	s, ok := inst.statuses[key]
	inst.mu.RUnlock()
	if !ok {
		return false
	}
	return s.Installed
}

func (inst *Installer) installPlan() []string {
	var plan []string
	if inst.backendAutoStarts() {
		plan = append(plan, inst.config.ActiveSD)
	}
	if pc, ok := inst.config.Process(config.LlamaCppProcessKey); ok && pc.AutoStart && pc.Install.Method != "" {
		plan = append(plan, config.LlamaCppProcessKey)
	}
	if pc, ok := inst.config.Process(config.AitkProcessKey); ok && pc.Install.Method != "" && aitkSeedsHere() {
		plan = append(plan, config.AitkProcessKey)
	}
	return plan
}

func (inst *Installer) backendAutoStarts() bool {
	backend, ok := inst.config.Backends[inst.config.ActiveSD]
	if !ok {
		return false
	}
	pc, ok := inst.config.Process(backend.ProcessKey)
	return ok && pc.AutoStart
}

func (inst *Installer) isBackendProcess(key string) bool {
	backend, ok := inst.config.Backends[inst.config.ActiveSD]
	return ok && backend.ProcessKey == key
}

func (inst *Installer) EnsureAllInstalled() {
	for _, key := range inst.installPlan() {
		if key == inst.config.ActiveSD && !inst.isRelease(key) && inst.backendBinaryExists() {
			log.Printf("[%s] backend binary present, skipping install", key)
			continue
		}
		ic := inst.getConfig(key)
		if ic == nil {
			continue
		}
		if inst.IsInstalled(key) {
			log.Printf("[%s] already installed, skipping", key)
			continue
		}
		log.Printf("[%s] installing...", key)
		if err := inst.Install(key); err != nil {
			log.Printf("[%s] install failed: %v (will retry on process start)", key, err)
		}
	}
}

func (inst *Installer) backendBinaryExists() bool {
	backend, ok := inst.config.Backends[inst.config.ActiveSD]
	if !ok {
		return false
	}
	binary := backend.Binary
	if pc, ok := inst.config.Process(backend.ProcessKey); ok && pc.Binary != "" {
		binary = pc.Binary
	}
	if binary == "" || !filepath.IsAbs(binary) {
		return false
	}
	_, err := os.Stat(binary)
	return err == nil
}

func (inst *Installer) EnsureInstalled(key, binary string) error {
	if inst.isBackendProcess(key) {
		if inst.getConfig(inst.config.ActiveSD) != nil {
			key = inst.config.ActiveSD
		}
	}
	if binary != "" && !inst.isRelease(key) {
		if strings.ContainsRune(binary, '/') {
			if _, err := os.Stat(binary); err == nil {
				return nil
			}
		} else {
			if _, err := exec.LookPath(binary); err == nil {
				return nil
			}
		}
	}
	return inst.ensureConfigured(key)
}

func (inst *Installer) ensureConfigured(key string) error {
	if inst.getConfig(key) == nil {
		return nil
	}
	return inst.Install(key)
}

func (inst *Installer) keyLock(key string) *sync.Mutex {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	lk, ok := inst.installMu[key]
	if !ok {
		lk = &sync.Mutex{}
		inst.installMu[key] = lk
	}
	return lk
}

func (inst *Installer) ensureStatus(key string) *process.RingBuffer {
	inst.mu.Lock()
	defer inst.mu.Unlock()

	if _, ok := inst.statuses[key]; !ok {
		s := &InstallStatus{Key: key}
		ic := inst.getConfig(key)
		if ic != nil {
			s.Installed = inst.checkInstalled(*ic)
		}
		inst.statuses[key] = s
	}

	lb, ok := inst.logs[key]
	if !ok {
		lb = process.NewRingBuffer(process.RingBufferSize)
		inst.logs[key] = lb
	}
	return lb
}

func (inst *Installer) getConfig(key string) *config.InstallConfig {
	if bc, ok := inst.config.Backends[key]; ok && bc.Install.Method != "" {
		return &bc.Install
	}
	if pc, ok := inst.config.Process(key); ok && pc.Install.Method != "" {
		return &pc.Install
	}
	return nil
}

func (inst *Installer) Install(key string) error {
	inst.running.RLock()
	defer inst.running.RUnlock()
	if err := inst.ctx.Err(); err != nil {
		return fmt.Errorf("install %s: %w", key, err)
	}
	lk := inst.keyLock(key)
	lk.Lock()
	defer lk.Unlock()

	lb := inst.ensureStatus(key)

	inst.mu.Lock()
	s := inst.statuses[key]
	if s.Installing {
		inst.mu.Unlock()
		return fmt.Errorf("already installing: %s", key)
	}
	if s.Installed {
		inst.mu.Unlock()
		return nil
	}

	ic := inst.getConfig(key)
	if ic == nil {
		inst.mu.Unlock()
		return fmt.Errorf("no install config for: %s", key)
	}

	s.Installing = true
	s.Progress = "starting"
	s.Error = ""
	inst.statuses[key] = s
	inst.mu.Unlock()

	err := inst.doInstall(inst.ctx, key, *ic, lb)

	inst.mu.Lock()
	s = inst.statuses[key]
	s.Installing = false
	if err != nil {
		s.Error = err.Error()
		s.Progress = "failed"
	} else {
		s.Installed = true
		s.Progress = "done"
		s.Version = ic.Version
	}
	inst.statuses[key] = s
	inst.mu.Unlock()

	if inst.OnProgress != nil {
		inst.OnProgress(key, s.Progress)
	}

	return err
}

func (inst *Installer) Logs(key string, n int) []string {
	inst.mu.Lock()
	lb := inst.logs[key]
	inst.mu.Unlock()
	if lb == nil {
		return nil
	}
	return lb.Lines(n)
}

func (inst *Installer) Status() map[string]InstallStatus {
	inst.mu.RLock()
	defer inst.mu.RUnlock()

	result := make(map[string]InstallStatus, len(inst.statuses))
	for k, s := range inst.statuses {
		result[k] = *s
	}
	return result
}

func (inst *Installer) doInstall(ctx context.Context, key string, ic config.InstallConfig, lb *process.RingBuffer) error {
	switch ic.Method {
	case config.InstallRelease:
		return inst.installRelease(ctx, key, ic, lb)
	case config.InstallAitk:
		return inst.installAitk(ctx, key, ic, lb)
	}
	return fmt.Errorf("unknown install method: %s", ic.Method)
}

func (inst *Installer) checkInstalled(ic config.InstallConfig) bool {
	switch ic.Method {
	case config.InstallRelease, config.InstallAitk:
		return ic.Target != "" && inst.releaseInstalled(ic)
	}
	return false
}

func (inst *Installer) isRelease(key string) bool {
	ic := inst.getConfig(key)
	return ic != nil && ic.Method == config.InstallRelease
}

func (inst *Installer) setProgress(key string, progress string) {
	inst.mu.Lock()
	if s, ok := inst.statuses[key]; ok {
		s.Progress = progress
		inst.statuses[key] = s
	}
	inst.mu.Unlock()
	if inst.OnProgress != nil {
		inst.OnProgress(key, progress)
	}
}

func (inst *Installer) Close() {
	inst.cancel()
	done := make(chan struct{})
	go func() {
		inst.running.Lock()
		close(done)
		inst.running.Unlock()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		log.Printf("installer: install still running after shutdown")
	}
}

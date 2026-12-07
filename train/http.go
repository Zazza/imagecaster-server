package train

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"imagecaster-server/fsutil"
)

const (
	minPhotos     = 10
	maxPhotos     = 100
	maxPhotoBytes = 30 << 20
	maxTotalBytes = 300 << 20
	maxFieldBytes = 4 << 10
	maxBodyBytes  = maxTotalBytes + 4<<20
)

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9_]{2,32}$`)
	genders  = map[string]bool{"man": true, "woman": true, "person": true}
	extByFmt = map[string]string{"jpeg": ".jpg", "png": ".png", "webp": ".webp"}
)

type httpError struct {
	status int
	code   string
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func errf(status int, code, format string, a ...any) *httpError {
	return &httpError{status: status, code: code, msg: fmt.Sprintf(format, a...)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[train] write response: %v", err)
	}
}

func writeError(w http.ResponseWriter, e *httpError) {
	writeJSON(w, e.status, map[string]any{"error": map[string]string{"code": e.code, "message": e.msg}})
}

func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		writeError(w, errf(http.StatusForbidden, "forbidden", "browser requests are not allowed"))
		return
	}
	p := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/train"), "/")
	switch {
	case p == "jobs" && r.Method == http.MethodPost:
		m.handleSubmit(w, r)
	case p == "jobs" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"jobs": m.list(r.URL.Query().Get("client"))})
	case strings.HasPrefix(p, "jobs/"):
		m.handleJob(w, r, strings.TrimPrefix(p, "jobs/"))
	case p == "faces" && r.Method == http.MethodPost:
		m.handleFaces(w, r)
	case p == "bases" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"bases": m.Bases()})
	case p == "people" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"people": m.people()})
	case p == "people" && r.Method == http.MethodPost:
		m.handleCreatePerson(w, r)
	case strings.HasPrefix(p, "people/") && strings.HasSuffix(p, "/rename") && r.Method == http.MethodPost:
		m.handleRenamePerson(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "people/"), "/rename"))
	case strings.HasPrefix(p, "people/") && strings.HasSuffix(p, "/rollback") && r.Method == http.MethodPost:
		m.handleRollback(w, strings.TrimSuffix(strings.TrimPrefix(p, "people/"), "/rollback"))
	case strings.HasPrefix(p, "people/") && strings.HasSuffix(p, "/display") && r.Method == http.MethodPost:
		m.handleDisplay(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "people/"), "/display"))
	case strings.HasPrefix(p, "people/") && strings.HasSuffix(p, "/identity") && r.Method == http.MethodPost:
		m.handleIdentity(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "people/"), "/identity"))
	case strings.HasPrefix(p, "people/") && r.Method == http.MethodDelete:
		m.handleDeletePerson(w, strings.TrimPrefix(p, "people/"))
	default:
		writeError(w, errf(http.StatusNotFound, "not_found", "not found: %s %s", r.Method, r.URL.Path))
	}
}

func (m *Manager) handleJob(w http.ResponseWriter, r *http.Request, rest string) {
	id, action, _ := strings.Cut(rest, "/")
	var (
		j  Job
		ok bool
	)
	switch {
	case action == "" && r.Method == http.MethodGet:
		j, ok = m.get(id)
	case action == "cancel" && r.Method == http.MethodPost:
		j, ok = m.cancelJob(id)
	case (action == "pause" || action == "resume") && r.Method == http.MethodPost:
		var code string
		if action == "pause" {
			j, code, ok = m.pauseJob(id)
		} else {
			j, code, ok = m.resumeJob(id)
		}
		if ok && code != "" {
			writeError(w, errf(http.StatusConflict, code, "training job %s is %s", id, j.Status))
			return
		}
	default:
		writeError(w, errf(http.StatusNotFound, "not_found", "not found: %s %s", r.Method, r.URL.Path))
		return
	}
	if !ok {
		writeError(w, errf(http.StatusNotFound, "not_found", "training job %s not found", id))
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (m *Manager) handleDeletePerson(w http.ResponseWriter, name string) {
	if !nameRe.MatchString(name) {
		writeError(w, errf(http.StatusNotFound, "not_found", "person %q not found", name))
		return
	}
	status, code := m.deletePerson(name)
	switch status {
	case http.StatusOK:
		writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
	case http.StatusConflict:
		writeError(w, errf(status, code, "person %q is being trained", name))
	case http.StatusNotFound:
		writeError(w, errf(status, code, "person %q not found", name))
	default:
		writeError(w, errf(status, code, "cannot delete person %q", name))
	}
}

func (m *Manager) handleRenamePerson(w http.ResponseWriter, r *http.Request, name string) {
	if !nameRe.MatchString(name) {
		writeError(w, errf(http.StatusNotFound, "not_found", "person %q not found", name))
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxFieldBytes)).Decode(&body); err != nil {
		writeError(w, errf(http.StatusBadRequest, "invalid_request", "expected JSON body {\"name\": ...}: %v", err))
		return
	}
	to := normalizeName(body.Name)
	if !nameRe.MatchString(to) {
		writeError(w, errf(http.StatusBadRequest, "invalid_request", "name must be 2-32 characters: latin letters, digits, _"))
		return
	}
	p, status, code := m.renamePerson(name, to)
	switch status {
	case http.StatusOK:
		writeJSON(w, http.StatusOK, map[string]any{"person": p})
	case http.StatusNotFound:
		writeError(w, errf(status, code, "person %q not found", name))
	case http.StatusConflict:
		writeError(w, errf(status, code, "name %q is already used", to))
	default:
		writeError(w, errf(status, code, "cannot rename person %q", name))
	}
}

func (m *Manager) handleRollback(w http.ResponseWriter, name string) {
	if !nameRe.MatchString(name) {
		writeError(w, errf(http.StatusNotFound, "not_found", "person %q not found", name))
		return
	}
	p, status, code := m.rollbackPerson(name)
	switch status {
	case http.StatusOK:
		writeJSON(w, http.StatusOK, map[string]any{"person": p})
	case http.StatusNotFound:
		writeError(w, errf(status, code, "person %q not found", name))
	case http.StatusConflict:
		if code == "busy" {
			writeError(w, errf(status, code, "person %q is being trained", name))
		} else {
			writeError(w, errf(status, code, "person %q has no previous version", name))
		}
	default:
		writeError(w, errf(status, code, "cannot roll back person %q", name))
	}
}

type submitForm struct {
	name, gender, base, client, clientRef string
	display                               string
	displayReplace                        bool
	photos, newPhotos                     int
	hold                                  bool
	mode                                  string
	photosAt                              *time.Time
}

func normalizeName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return '_'
		}
		return r
	}, s)
}

func (m *Manager) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if !m.Available() {
		writeError(w, errf(http.StatusServiceUnavailable, "not_available", "LoRA training is not installed on this server"))
		return
	}
	id, err := newID()
	if err != nil {
		writeError(w, errf(http.StatusInternalServerError, "internal", "%v", err))
		return
	}
	dir := m.jobDir(id)
	keep := false
	defer func() {
		if !keep {
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("[train] remove rejected upload %s: %v", id, err)
			}
		}
	}()
	form, herr := m.readUpload(w, r, dir)
	if herr != nil {
		writeError(w, herr)
		return
	}
	if herr := validateForm(form); herr != nil {
		writeError(w, herr)
		return
	}
	if form.mode == "" {
		form.mode = modeFull
	}
	replace := replacesPerson(form.mode)
	if replace {
		pf, err := readPersonFile(m.personPath(form.name))
		if err != nil {
			writeError(w, errf(http.StatusNotFound, "not_found", "person %q not found", form.name))
			return
		}
		form.base, form.display, form.displayReplace = pf.Base, pf.DisplayName, false
		if genders[pf.Gender] {
			form.gender = pf.Gender
		}
	}
	if form.base == "" {
		form.base = baseZImage
	}
	if !m.baseAvailable(form.base) {
		writeError(w, errf(http.StatusBadRequest, "base_unavailable", "%s model files are missing on the server", form.base))
		return
	}
	trigger := form.name + "_" + form.gender
	if err := writeCaptions(filepath.Join(dir, datasetDir), form.gender); err != nil {
		writeError(w, errf(http.StatusInternalServerError, "internal", "write captions: %v", err))
		return
	}

	m.mu.Lock()
	if form.clientRef != "" {
		for _, j := range m.jobs {
			if j.holdsName() && j.Client == form.client && j.ClientRef == form.clientRef {
				snap := m.snapshot(j)
				m.mu.Unlock()
				writeJSON(w, http.StatusOK, snap)
				return
			}
		}
	}
	if replace {
		for _, j := range m.jobs {
			if j.Name == form.name && j.holdsName() {
				m.mu.Unlock()
				writeError(w, errf(http.StatusConflict, "busy", "person %q is already training", form.name))
				return
			}
		}
	} else if m.nameTakenLocked(form.name) {
		m.mu.Unlock()
		writeError(w, errf(http.StatusConflict, "name_taken", "name %q is already used", form.name))
		return
	}
	if d, ok := m.displayFoldLocked(form.name); !replace && ok && !strings.EqualFold(d, form.display) {
		m.mu.Unlock()
		writeError(w, errf(http.StatusConflict, "name_taken", "name %q is already used as a person name (%s)", form.name, d))
		return
	}
	if !replace {
		form.display = m.canonicalDisplayLocked(form.display)
	}
	holder := m.displayHolderLocked(form.display, form.base, form.name)
	jobHolder := m.displayJobHolderLocked(form.display, form.base, form.name)
	if holder == "" {
		holder = jobHolder
	}
	if clash := m.techNameClashLocked(form.display, form.name); clash != "" {
		holder, form.displayReplace = clash, false
	}
	if holder != "" && !form.displayReplace {
		m.mu.Unlock()
		writeError(w, errf(http.StatusConflict, "display_taken", "display name %q is already used by %s", form.display, holder))
		return
	}
	if jobHolder != "" {
		m.clearJobDisplayLocked(jobHolder)
	}
	status := statusQueued
	if form.hold {
		status = statusPaused
	}
	now := time.Now()
	j := &Job{
		ID: id, Client: form.client, ClientRef: form.clientRef, Name: form.name, Trigger: trigger,
		Gender: form.gender, Base: form.base, DisplayName: form.display, DisplayReplace: form.displayReplace, Photos: form.photos + form.newPhotos,
		Mode: form.mode, Steps: m.cfg.Steps, PhotosAt: form.photosAt, Status: status,
		Progress: Progress{Steps: m.cfg.Steps}, CreatedAt: &now,
	}
	m.jobs[id] = j
	m.persist(j)
	snap := m.snapshot(j)
	keep = true
	m.mu.Unlock()
	m.notify()
	writeJSON(w, http.StatusAccepted, snap)
}

func validateForm(f submitForm) *httpError {
	if !nameRe.MatchString(f.name) {
		return errf(http.StatusBadRequest, "invalid_request", "name must be 2-32 characters: latin letters, digits, _")
	}
	if !genders[f.gender] {
		return errf(http.StatusBadRequest, "invalid_request", "gender must be man, woman or person")
	}
	if f.base != "" && !knownBase(f.base) {
		return errf(http.StatusBadRequest, "invalid_request", "base must be %s, %s, %s, %s or %s", baseZImage, baseMoss, baseSDXL, baseFlux2, baseFlux1)
	}
	if !modes[f.mode] {
		return errf(http.StatusBadRequest, "invalid_request", "mode must be full or retrain")
	}
	if f.newPhotos > 0 {
		return errf(http.StatusBadRequest, "invalid_request", "new_photos is no longer supported: send all photos as photos")
	}
	if n := f.photos; n < minPhotos || n > maxPhotos {
		return errf(http.StatusBadRequest, "invalid_request", "need %d-%d photos, got %d", minPhotos, maxPhotos, n)
	}
	return nil
}

func (m *Manager) handleCreatePerson(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string `json:"name"`
		Gender      string `json:"gender"`
		Base        string `json:"base"`
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxFieldBytes)).Decode(&body); err != nil {
		writeError(w, errf(http.StatusBadRequest, "invalid_request", "expected JSON body {\"name\": ..., \"gender\": ...}: %v", err))
		return
	}
	display, derr := normalizeDisplay(body.DisplayName)
	if derr != nil {
		writeError(w, errf(http.StatusBadRequest, "invalid_request", "%v", derr))
		return
	}
	name := normalizeName(body.Name)
	p, status, code := m.createPerson(name, strings.ToLower(body.Gender), body.Base, display)
	switch status {
	case http.StatusOK:
		writeJSON(w, status, map[string]any{"person": p})
	case http.StatusBadRequest:
		writeError(w, errf(status, code, "name must be 2-32 characters: latin letters, digits, _; gender must be man, woman or person; base must be a known model base"))
	case http.StatusConflict:
		switch code {
		case "busy":
			writeError(w, errf(status, code, "person %q is already training", name))
		case "display_taken":
			writeError(w, errf(status, code, "display name %q is already used by another person", display))
		default:
			writeError(w, errf(status, code, "name %q is already used", name))
		}
	default:
		writeError(w, errf(status, code, "cannot create person %q", name))
	}
}

func (m *Manager) createPerson(name, gender, base, display string) (Person, int, string) {
	if !nameRe.MatchString(name) || !genders[gender] || (base != "" && !knownBase(base)) {
		return Person{}, http.StatusBadRequest, "invalid_request"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.Name == name && j.holdsName() {
			return Person{}, http.StatusConflict, "busy"
		}
	}
	if m.nameTakenLocked(name) {
		return Person{}, http.StatusConflict, "name_taken"
	}
	if d, ok := m.displayFoldLocked(name); ok && !strings.EqualFold(d, display) {
		return Person{}, http.StatusConflict, "name_taken"
	}
	display = m.canonicalDisplayLocked(display)
	holder := m.displayHolderLocked(display, personBase(base), name)
	if holder == "" {
		holder = m.displayJobHolderLocked(display, personBase(base), name)
	}
	if clash := m.techNameClashLocked(display, name); clash != "" {
		holder = clash
	}
	if holder != "" {
		return Person{}, http.StatusConflict, "display_taken"
	}
	now := time.Now()
	pf := personFile{Person: Person{Name: name, Trigger: name + "_" + gender, Gender: gender, Base: personBase(base), DisplayName: display, CreatedAt: &now}}
	data, err := json.MarshalIndent(pf, "", "  ")
	if err == nil {
		err = fsutil.WriteFileAtomic(m.personPath(name), data, 0o644)
	}
	if err != nil {
		log.Printf("[train] create person %s: %v", name, err)
		return Person{}, http.StatusInternalServerError, "internal"
	}
	return pf.public(), http.StatusOK, ""
}

func (m *Manager) readUpload(w http.ResponseWriter, r *http.Request, dir string) (submitForm, *httpError) {
	dst := filepath.Join(dir, datasetDir)
	var f submitForm
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		return f, errf(http.StatusBadRequest, "invalid_request", "expected multipart/form-data: %v", err)
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return f, errf(http.StatusInternalServerError, "internal", "%v", err)
	}
	var total int64
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return f, uploadErr(err)
		}
		herr := m.readPart(part, dir, &f, &total)
		if cerr := part.Close(); cerr != nil && herr == nil {
			herr = uploadErr(cerr)
		}
		if herr != nil {
			return f, herr
		}
	}
	return f, nil
}

func (m *Manager) readPart(part *multipart.Part, dir string, f *submitForm, total *int64) *httpError {
	if part.FileName() == "" {
		b, err := io.ReadAll(io.LimitReader(part, maxFieldBytes))
		if err != nil {
			return uploadErr(err)
		}
		v := strings.TrimSpace(string(b))
		switch part.FormName() {
		case "name":
			f.name = normalizeName(v)
		case "gender":
			f.gender = strings.ToLower(v)
		case "base":
			f.base = v
		case "client":
			f.client = v
		case "client_ref":
			f.clientRef = v
		case "start":
			f.hold = strings.EqualFold(v, "false")
		case "display_name":
			d, err := normalizeDisplay(v)
			if err != nil {
				return errf(http.StatusBadRequest, "invalid_request", "%v", err)
			}
			f.display = d
		case "mode":
			f.mode = strings.ToLower(v)
		case "photos_at":
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				return errf(http.StatusBadRequest, "invalid_request", "photos_at must be RFC 3339: %v", err)
			}
			f.photosAt = &t
		case "display_replace":
			f.displayReplace = v == "1" || strings.EqualFold(v, "true")
		}
		return nil
	}
	switch part.FormName() {
	case "photos":
		f.photos++
	case "new_photos":
		f.newPhotos++
	default:
		return nil
	}
	if f.photos+f.newPhotos > maxPhotos {
		return errf(http.StatusBadRequest, "invalid_request", "at most %d photos", maxPhotos)
	}
	if part.FormName() == "new_photos" {
		if _, err := io.Copy(io.Discard, part); err != nil {
			return uploadErr(err)
		}
		return nil
	}
	return savePhoto(part, filepath.Join(dir, datasetDir), f.photos, total)
}

func savePhoto(part io.Reader, dst string, n int, total *int64) *httpError {
	tmp := filepath.Join(dst, fmt.Sprintf("%03d.part", n))
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return errf(http.StatusInternalServerError, "internal", "%v", err)
	}
	written, copyErr := io.Copy(out, io.LimitReader(part, maxPhotoBytes+1))
	if err := out.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	if copyErr != nil {
		return uploadErr(copyErr)
	}
	*total += written
	if written > maxPhotoBytes {
		return errf(http.StatusRequestEntityTooLarge, "too_large", "photo %d is larger than %d MB", n, maxPhotoBytes>>20)
	}
	if *total > maxTotalBytes {
		return errf(http.StatusRequestEntityTooLarge, "too_large", "photos are larger than %d MB in total", maxTotalBytes>>20)
	}
	format, herr := imageFormat(tmp)
	if herr != nil {
		return herr
	}
	if err := os.Rename(tmp, filepath.Join(dst, fmt.Sprintf("%03d%s", n, extByFmt[format]))); err != nil {
		return errf(http.StatusInternalServerError, "internal", "%v", err)
	}
	return nil
}

func imageFormat(path string) (string, *httpError) {
	in, err := os.Open(path)
	if err != nil {
		return "", errf(http.StatusInternalServerError, "internal", "%v", err)
	}
	defer in.Close()
	cfg, format, err := image.DecodeConfig(in)
	if err != nil || extByFmt[format] == "" {
		return "", errf(http.StatusBadRequest, "invalid_request", "file is not a JPEG, PNG or WebP image")
	}
	if cfg.Width == 0 || cfg.Height == 0 {
		return "", errf(http.StatusBadRequest, "invalid_request", "image is empty")
	}
	return format, nil
}

func uploadErr(err error) *httpError {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return errf(http.StatusRequestEntityTooLarge, "too_large", "request is larger than %d MB", maxBodyBytes>>20)
	}
	return errf(http.StatusBadRequest, "invalid_request", "bad upload: %v", err)
}

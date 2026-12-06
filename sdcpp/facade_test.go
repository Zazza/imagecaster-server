package sdcpp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pngB64(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 10), G: uint8(y * 10), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func imageSize(t *testing.T, s string) (int, int) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	require.NoError(t, err)
	img, _, err := image.Decode(bytes.NewReader(raw))
	require.NoError(t, err)
	return img.Bounds().Dx(), img.Bounds().Dy()
}

// rgbaB64 is a PNG with an alpha channel (a screenshot): the engine's DGL
// upscale() refuses it, the server has to flatten it first. One pixel is
// left transparent — Go's encoder writes an opaque NRGBA as plain RGB.
func rgbaB64(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 10), G: uint8(y * 10), B: 128, A: 255})
		}
	}
	img.SetNRGBA(0, 0, color.NRGBA{A: 0})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// pngColorType reads the PNG IHDR colour type: 2 is RGB, 6 is RGBA.
func pngColorType(t *testing.T, s string) byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	require.NoError(t, err)
	require.Equal(t, "PNG", string(raw[1:4]))
	return raw[25]
}

type fakeJob struct {
	id     string
	batch  int
	failed bool
	dgl    string
}

type fakeSD struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	bodies   []map[string]any
	jobs     map[string]*fakeJob
	upscales []map[string]any
	dglJobs  []map[string]any
	capGets  int
	notReady int
	crash    bool
	loras    []map[string]any

	hold atomic.Bool

	unload404    atomic.Bool
	upscale404   atomic.Bool
	dglNoInputs  atomic.Bool
	computeFails atomic.Int32
	unloadCalls  atomic.Int32
}

func newFakeSD(t *testing.T) *fakeSD {
	t.Helper()
	f := &fakeSD{t: t, jobs: map[string]*fakeJob{}, loras: []map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sdcpp/v1/img_gen", f.handleImgGen)
	mux.HandleFunc("GET /sdcpp/v1/jobs/{id}", f.handleJob)
	mux.HandleFunc("POST /sdcpp/v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, map[string]any{}) })
	mux.HandleFunc("POST /sdcpp/v1/upscale", f.handleUpscale)
	mux.HandleFunc("POST /sdcpp/v1/dgl/jobs", f.handleDGL)
	mux.HandleFunc("POST /sdcpp/v1/models/unload", f.handleUnload)
	mux.HandleFunc("GET /sdcpp/v1/capabilities", f.handleCapabilities)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("fake sd-server: unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeSD) handleImgGen(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, body)
	batch := 1
	if v, ok := body["batch_count"].(float64); ok && v > 0 {
		batch = int(v)
	}
	id := fmt.Sprintf("job_%d", len(f.bodies))
	failed := false
	if f.computeFails.Load() > 0 {
		f.computeFails.Add(-1)
		failed = true
	}
	f.jobs[id] = &fakeJob{id: id, batch: batch, failed: failed}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "status": "queued"})
}

func (f *fakeSD) handleJob(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	crash := f.crash
	job := f.jobs[r.PathValue("id")]
	f.mu.Unlock()
	if crash {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
		return
	}
	if job == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	if f.hold.Load() {
		writeJSON(w, http.StatusOK, map[string]any{"id": job.id, "status": "generating"})
		return
	}
	if job.failed {
		writeJSON(w, http.StatusOK, map[string]any{"id": job.id, "status": "failed", "error": map[string]any{"code": "sd_failed", "message": "sd.cpp: line 61, column 14: diffusion compute failed"}})
		return
	}
	if job.dgl != "" {
		writeJSON(w, http.StatusOK, map[string]any{"id": job.id, "status": "completed", "result": map[string]any{
			"type": "dict", "outputs": []any{},
			"media": []map[string]any{{"name": "result", "mime_type": "image/png", "b64_json": job.dgl}},
		}})
		return
	}
	images := make([]map[string]any, job.batch)
	for i := range images {
		images[i] = map[string]any{"index": i, "b64_json": pngB64(f.t, 8, 8)}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": job.id, "status": "completed", "result": map[string]any{"images": images}})
}

func (f *fakeSD) handleUpscale(w http.ResponseWriter, r *http.Request) {
	if f.upscale404.Load() {
		// the route is gone: sd.cpp answers with an empty 404, no JSON error
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	f.mu.Lock()
	f.upscales = append(f.upscales, body)
	f.mu.Unlock()
	src, _ := body["image"].(string)
	raw, _ := base64.StdEncoding.DecodeString(src)
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unreadable image"})
		return
	}
	b := img.Bounds()
	writeJSON(w, http.StatusOK, map[string]any{"images": []map[string]any{{"index": 0, "b64_json": pngB64(f.t, b.Dx()*4, b.Dy()*4)}}})
}

// handleDGL is the DGL job route of sd.cpp with named inputs (#2508): the
// picture comes as bytes, the result is inline media. dglNoInputs is an
// sd.cpp before #2508: it takes a source only and rejects inputs. Like the
// engine's upscale(), the fake refuses a picture that is not opaque RGB.
func (f *fakeSD) handleDGL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string `json:"source"`
		Inputs map[string]struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"inputs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Source == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Expected non-empty UTF-8 source"})
		return
	}
	if f.dglNoInputs.Load() && body.Inputs != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "DGL input 'image_data' has an unsupported type"})
		return
	}
	f.mu.Lock()
	f.dglJobs = append(f.dglJobs, map[string]any{"source": body.Source, "inputs": body.Inputs})
	id := fmt.Sprintf("dgl_%d", len(f.dglJobs))
	raw, _ := base64.StdEncoding.DecodeString(body.Inputs["image_data"].Value)
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		f.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid image data"})
		return
	}
	if !isOpaqueRGB(img) {
		f.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "upscale requires RGB and output at most 64 megapixels at the model's actual scale"})
		return
	}
	f.jobs[id] = &fakeJob{id: id, dgl: pngB64(f.t, img.Bounds().Dx()*4, img.Bounds().Dy()*4)}
	f.mu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "status": "queued", "kind": "dgl"})
}

// isOpaqueRGB mirrors what the engine's upscale() accepts: no alpha
// channel, or an alpha channel that is fully opaque.
func isOpaqueRGB(img image.Image) bool {
	switch im := img.(type) {
	case *image.NRGBA:
		for i := 3; i < len(im.Pix); i += 4 {
			if im.Pix[i] != 0xff {
				return false
			}
		}
		return true
	case *image.RGBA:
		for i := 3; i < len(im.Pix); i += 4 {
			if im.Pix[i] != 0xff {
				return false
			}
		}
		return true
	case *image.Gray, *image.YCbCr, *image.CMYK:
		return true
	}
	return false
}

func (f *fakeSD) handleCapabilities(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capGets++
	if f.notReady > 0 {
		f.notReady--
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "loading"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"loras": f.loras})
}

func (f *fakeSD) imgGenBodies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.bodies...)
}

func (f *fakeSD) set(fn func(f *fakeSD)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

type fakeRestarter struct {
	mu        sync.Mutex
	calls     [][]string
	onRestart func()
}

func (r *fakeRestarter) RestartWithArgs(args []string) error {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), args...))
	hook := r.onRestart
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (r *fakeRestarter) setHook(fn func()) {
	r.mu.Lock()
	r.onRestart = fn
	r.mu.Unlock()
}

func (r *fakeRestarter) Calls() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]string(nil), r.calls...)
}

type testEnv struct {
	sd   *fakeSD
	rs   *fakeRestarter
	dirs modelDirs
	cfg  Config
	f    *Facade
}

var testBaseArgs = []string{"--listen-port", "7861", "--host", "127.0.0.1"}

func newEnv(t *testing.T, opts ...func(*Config)) *testEnv {
	t.Helper()
	sd := newFakeSD(t)
	d := newModelDirs(t)
	cfg := d.cfg
	cfg.BaseURL = sd.srv.URL
	cfg.BaseArgs = append([]string(nil), testBaseArgs...)
	cfg.PollInterval = 5 * time.Millisecond
	cfg.ReadyTimeout = 2 * time.Second
	touch(t, filepath.Join(cfg.UpscalerDir, "RealESRGAN_x4plus.pth"))
	touch(t, filepath.Join(cfg.LoraDir, "detail.safetensors"))
	touch(t, filepath.Join(cfg.LoraDir, "styles", "sub.safetensors"))
	for _, o := range opts {
		o(&cfg)
	}
	rs := &fakeRestarter{}
	return &testEnv{sd: sd, rs: rs, dirs: d, cfg: cfg, f: New(cfg, rs, nil)}
}

func (e *testEnv) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	rec := httptest.NewRecorder()
	e.f.ServeHTTP(rec, httptest.NewRequest(method, path, rd))
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &m), "body: %s", rec.Body.String())
	return m
}

func sub(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	require.True(t, ok, "%s must be an object in %v", key, m)
	return v
}

func model(checkpoint string, modules ...string) map[string]any {
	if modules == nil {
		modules = []string{}
	}
	return map[string]any{"checkpoint": checkpoint, "modules": modules}
}

func jobBody(kind string, m map[string]any, params map[string]any) map[string]any {
	b := map[string]any{"kind": kind, "client": "test", "params": params}
	if m != nil {
		b["model"] = m
	}
	return b
}

func txt(params map[string]any) map[string]any {
	return jobBody("txt2img", model("sdxl_base.safetensors"), params)
}

func (e *testEnv) submit(t *testing.T, body map[string]any) (int, map[string]any) {
	t.Helper()
	rec := e.do(t, http.MethodPost, "/jobs", body)
	return rec.Code, decodeMap(t, rec)
}

func (e *testEnv) wait(t *testing.T, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := decodeMap(t, e.do(t, http.MethodGet, "/jobs/"+id, nil))
		if terminal(st["status"].(string)) {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return nil
}

func (e *testEnv) run(t *testing.T, body map[string]any) (map[string]any, []string, map[string]any) {
	t.Helper()
	code, st := e.submit(t, body)
	require.Equal(t, http.StatusAccepted, code, st)
	st = e.wait(t, st["id"].(string))
	if st["status"] != statusCompleted {
		return st, nil, nil
	}
	res := decodeMap(t, e.do(t, http.MethodGet, "/jobs/"+st["id"].(string)+"/result", nil))
	var imgs []string
	for _, v := range res["images"].([]any) {
		imgs = append(imgs, v.(string))
	}
	return st, imgs, sub(t, res, "info")
}

func (e *testEnv) kleinModel() map[string]any {
	return model("flux-2-klein-4b.safetensors", e.dirs.te, e.dirs.vae)
}

func TestJobModel_RestartsWithBaseAndModelArgs(t *testing.T) {
	cases := []struct {
		name  string
		model func(e *testEnv) map[string]any
		want  func(e *testEnv) map[string]string
	}{
		{
			"sdxl",
			func(e *testEnv) map[string]any { return model("sdxl_base.safetensors") },
			func(e *testEnv) map[string]string {
				return map[string]string{"--model": filepath.Join(e.cfg.ModelsDir, "sdxl_base.safetensors")}
			},
		},
		{
			"klein",
			func(e *testEnv) map[string]any { return e.kleinModel() },
			func(e *testEnv) map[string]string {
				return map[string]string{
					"--diffusion-model": filepath.Join(e.cfg.ModelsDir, "flux-2-klein-4b.safetensors"),
					"--llm":             e.dirs.te,
					"--vae":             e.dirs.vae,
				}
			},
		},
		{
			"moss",
			func(e *testEnv) map[string]any { return model("moss_v1.safetensors", e.dirs.te, e.dirs.vae) },
			func(e *testEnv) map[string]string {
				return map[string]string{
					"--diffusion-model": filepath.Join(e.cfg.ModelsDir, "moss_v1.safetensors"),
					"--llm":             e.dirs.te,
					"--vae":             e.dirs.vae,
					"--tokenizer":       filepath.Join(e.cfg.TokenizerDir, "moss.tokenizer.json"),
				}
			},
		},
		{
			"z-image via alias",
			func(e *testEnv) map[string]any { return model("z-image-turbo-aio.safetensors") },
			func(e *testEnv) map[string]string {
				return map[string]string{"--diffusion-model": "/m/z.gguf", "--llm": "/m/q.gguf", "--vae": "/m/ae.safetensors"}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, func(c *Config) {
				c.Aliases = map[string][]string{"z-image-turbo-aio.safetensors": {"--diffusion-model", "/m/z.gguf", "--llm", "/m/q.gguf", "--vae", "/m/ae.safetensors"}}
			})
			st, _, _ := e.run(t, jobBody("txt2img", tc.model(e), map[string]any{"prompt": "p"}))
			require.Equal(t, statusCompleted, st["status"], st)
			calls := e.rs.Calls()
			require.Len(t, calls, 1)
			assert.Equal(t, testBaseArgs, calls[0][:len(testBaseArgs)])
			assert.Equal(t, tc.want(e), flagValues(t, calls[0][len(testBaseArgs):]))
		})
	}
}

func TestJobModel_RestartOnlyWhenArgsChange(t *testing.T) {
	e := newEnv(t)
	otherVAE := touch(t, filepath.Join(e.cfg.VAEDir, "ae.safetensors"))
	steps := []struct {
		name      string
		model     map[string]any
		wantCalls int
	}{
		{"first model", model("sdxl_base.safetensors"), 1},
		{"same model again", model("sdxl_base.safetensors"), 1},
		{"same model with klein flag", map[string]any{"checkpoint": "sdxl_base.safetensors", "klein_reference": true}, 1},
		{"other model", model("flux1-dev.gguf"), 2},
		{"klein", e.kleinModel(), 3},
		{"klein same modules", e.kleinModel(), 3},
		{"klein other vae", model("flux-2-klein-4b.safetensors", e.dirs.te, otherVAE), 4},
	}
	for _, s := range steps {
		st, _, _ := e.run(t, jobBody("txt2img", s.model, map[string]any{"prompt": "p"}))
		require.Equal(t, statusCompleted, st["status"], "%s: %v", s.name, st)
		assert.Len(t, e.rs.Calls(), s.wantCalls, s.name)
	}
}

func TestJobModel_ModelArgsError400(t *testing.T) {
	for _, ckpt := range []string{"z-image-turbo-aio.safetensors", "flux-2-klein-4b.safetensors", "moss_v1.safetensors"} {
		t.Run(ckpt, func(t *testing.T) {
			e := newEnv(t)
			code, m := e.submit(t, jobBody("txt2img", model(ckpt), map[string]any{"prompt": "p"}))
			require.Equal(t, http.StatusBadRequest, code, m)
			assert.Equal(t, "invalid_params", sub(t, m, "error")["code"])
			assert.Empty(t, e.rs.Calls())
		})
	}
}

func TestJobModel_WaitsForReadyAfterRestart(t *testing.T) {
	e := newEnv(t)
	var before int
	e.rs.setHook(func() {
		e.sd.set(func(f *fakeSD) {
			before = f.capGets
			f.notReady = 3
		})
	})
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	var gets, left int
	e.sd.set(func(f *fakeSD) { gets, left = f.capGets, f.notReady })
	assert.Equal(t, 0, left)
	assert.GreaterOrEqual(t, gets-before, 4)
}

func TestJobModel_VAE(t *testing.T) {
	restartVAEs := func(t *testing.T, e *testEnv, m map[string]any) []string {
		st, _, _ := e.run(t, jobBody("txt2img", m, map[string]any{"prompt": "p"}))
		require.Equal(t, statusCompleted, st["status"], st)
		calls := e.rs.Calls()
		require.Len(t, calls, 1)
		args := calls[0][len(testBaseArgs):]
		var vaes []string
		for i, a := range args {
			if a == "--vae" {
				vaes = append(vaes, args[i+1])
			}
		}
		assert.Equal(t, filepath.Join(e.cfg.ModelsDir, "sdxl_base.safetensors"), flagValues(t, args)["--model"])
		return vaes
	}
	t.Run("module VAE wins over vae", func(t *testing.T) {
		for _, name := range []string{"absolute", "file name"} {
			e := newEnv(t)
			touch(t, filepath.Join(e.cfg.VAEDir, "sdxl_vae.safetensors"))
			mod := e.dirs.vae
			if name == "file name" {
				mod = filepath.Base(mod)
			}
			m := model("sdxl_base.safetensors", mod)
			m["vae"] = "sdxl_vae.safetensors"
			assert.Equal(t, []string{e.dirs.vae}, restartVAEs(t, e, m), name)
		}
	})
	t.Run("vae without modules", func(t *testing.T) {
		e := newEnv(t)
		sdVAE := touch(t, filepath.Join(e.cfg.VAEDir, "sdxl_vae.safetensors"))
		m := model("sdxl_base.safetensors")
		m["vae"] = "sdxl_vae.safetensors"
		assert.Equal(t, []string{sdVAE}, restartVAEs(t, e, m))
	})
	t.Run("vae outside rejected", func(t *testing.T) {
		e := newEnv(t)
		m := model("sdxl_base.safetensors")
		m["vae"] = "../../../etc/x.safetensors"
		code, body := e.submit(t, jobBody("txt2img", m, map[string]any{"prompt": "p"}))
		assert.Equal(t, http.StatusBadRequest, code, body)
		assert.Empty(t, e.rs.Calls())
	})
}

func TestTxt2Img_BasicMapping(t *testing.T) {
	e := newEnv(t)
	st, imgs, info := e.run(t, txt(map[string]any{
		"prompt": "a cat on a chair", "negative_prompt": "blurry", "width": 512, "height": 768,
		"steps": 20, "cfg_scale": 6.5, "seed": 42, "sampler": "dpm++2m", "scheduler": "karras",
	}))
	require.Equal(t, statusCompleted, st["status"], st)
	bodies := e.sd.imgGenBodies()
	require.Len(t, bodies, 1)
	b := bodies[0]
	assert.Equal(t, "a cat on a chair", b["prompt"])
	assert.Equal(t, "blurry", b["negative_prompt"])
	assert.EqualValues(t, 512, b["width"])
	assert.EqualValues(t, 768, b["height"])
	assert.EqualValues(t, 42, b["seed"])
	sp := sub(t, b, "sample_params")
	assert.Equal(t, "dpm++2m", sp["sample_method"])
	assert.Equal(t, "karras", sp["scheduler"])
	assert.EqualValues(t, 20, sp["sample_steps"])
	assert.EqualValues(t, 6.5, sub(t, sp, "guidance")["txt_cfg"])
	require.Len(t, imgs, 1)
	w, h := imageSize(t, imgs[0])
	assert.Equal(t, 8, w)
	assert.Equal(t, 8, h)
	assert.EqualValues(t, 42, info["seed"])
	assert.Equal(t, "dpm++2m", info["sampler"])
}

func TestTxt2Img_DefaultSchedulerNotSent(t *testing.T) {
	e := newEnv(t)
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p", "sampler": "euler", "scheduler": ""}))
	require.Equal(t, statusCompleted, st["status"], st)
	sp := sub(t, e.sd.imgGenBodies()[0], "sample_params")
	assert.Equal(t, "euler", sp["sample_method"])
	_, present := sp["scheduler"]
	assert.False(t, present)
}

func loraOf(t *testing.T, b map[string]any) []map[string]any {
	t.Helper()
	got := []map[string]any{}
	if v, ok := b["lora"].([]any); ok {
		for _, r := range v {
			m := r.(map[string]any)
			got = append(got, map[string]any{"path": m["path"], "multiplier": m["multiplier"]})
		}
	}
	return got
}

func TestTxt2Img_LoraFromPrompt(t *testing.T) {
	cases := []struct {
		name      string
		prompt    string
		wantLora  []map[string]any
		wantParts []string
	}{
		{
			"two loras", "a cat <lora:detail:0.8> on a chair <lora:sub:1.2>",
			[]map[string]any{{"path": "detail.safetensors", "multiplier": 0.8}, {"path": "styles/sub.safetensors", "multiplier": 1.2}},
			[]string{"a cat", "on a chair"},
		},
		{"only lora tag", "<lora:detail:1>", []map[string]any{{"path": "detail.safetensors", "multiplier": 1.0}}, nil},
		{"missing lora dropped", "a cat <lora:ghost:0.7> on a chair <lora:detail:0.8>", []map[string]any{{"path": "detail.safetensors", "multiplier": 0.8}}, []string{"a cat", "on a chair"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			st, _, info := e.run(t, txt(map[string]any{"prompt": tc.prompt, "seed": 1}))
			require.Equal(t, statusCompleted, st["status"], st)
			b := e.sd.imgGenBodies()[0]
			prompt, _ := b["prompt"].(string)
			assert.NotContains(t, prompt, "<lora")
			assert.NotContains(t, prompt, "ghost")
			for _, part := range tc.wantParts {
				assert.Contains(t, prompt, part)
			}
			if tc.wantParts == nil {
				assert.Empty(t, strings.TrimSpace(prompt))
			}
			assert.ElementsMatch(t, tc.wantLora, loraOf(t, b))
			assert.Equal(t, tc.prompt, info["prompt"])
		})
	}
}

func TestTxt2Img_LorasFromSDServerWithoutLoraDir(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.LoraDir = "" })
	e.sd.set(func(f *fakeSD) { f.loras = []map[string]any{{"name": "detail", "path": "detail.safetensors"}} })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "a <lora:detail:0.5>"}))
	require.Equal(t, statusCompleted, st["status"], st)
	assert.Equal(t, []map[string]any{{"path": "detail.safetensors", "multiplier": 0.5}}, loraOf(t, e.sd.imgGenBodies()[0]))
	rec := e.do(t, http.MethodGet, "/loras", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"detail.safetensors"`)
}

func TestLorasNamedWithoutAnyExtension(t *testing.T) {
	e := newEnv(t)
	touch(t, filepath.Join(e.cfg.LoraDir, "old.pt"))
	touch(t, filepath.Join(e.cfg.LoraDir, "x.sft"))
	var body struct {
		Loras []loraEntry `json:"loras"`
	}
	require.NoError(t, json.Unmarshal(e.do(t, http.MethodGet, "/loras", nil).Body.Bytes(), &body))
	names := map[string]bool{}
	for _, l := range body.Loras {
		names[l.Name] = true
	}
	assert.True(t, names["old"], names)
	assert.True(t, names["x"], names)
}

func TestTxt2Img_BadLoraWeight400(t *testing.T) {
	e := newEnv(t)
	code, m := e.submit(t, txt(map[string]any{"prompt": "a <lora:detail:abc>"}))
	assert.Equal(t, http.StatusBadRequest, code, m)
}

func TestTxt2Img_BatchAndSeed(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
		seed   float64
		batch  float64
	}{
		{"batch", map[string]any{"prompt": "p", "seed": 7, "batch_size": 3}, 7, 3},
		{"random seed", map[string]any{"prompt": "p", "seed": -1, "batch_size": 2}, -1, 2},
		{"seed missing", map[string]any{"prompt": "p"}, -1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			st, imgs, info := e.run(t, txt(tc.params))
			require.Equal(t, statusCompleted, st["status"], st)
			b := e.sd.imgGenBodies()[0]
			assert.EqualValues(t, tc.batch, b["batch_count"])
			assert.Len(t, imgs, int(tc.batch))
			seed, _ := b["seed"].(float64)
			if tc.seed < 0 {
				assert.GreaterOrEqual(t, seed, 0.0)
			} else {
				assert.Equal(t, tc.seed, seed)
			}
			assert.EqualValues(t, seed, info["seed"])
			assert.Len(t, info["all_seeds"], int(tc.batch))
		})
	}
}

func TestTxt2Img_Hires(t *testing.T) {
	cases := []struct {
		name  string
		hires map[string]any
		want  map[string]any
	}{
		{"latent default", map[string]any{"enable": true, "upscaler": "", "scale": 2, "steps": 12, "denoising": 0.45},
			map[string]any{"upscaler": "Latent", "scale": 2.0, "steps": 12.0, "denoising_strength": 0.45, "target_width": 0.0, "target_height": 0.0}},
		{"model upscaler with target size", map[string]any{"enable": true, "upscaler": "RealESRGAN_x4plus", "resize_x": 1024, "resize_y": 1536, "steps": 8, "denoising": 0.3},
			map[string]any{"upscaler": "RealESRGAN_x4plus", "target_width": 1024.0, "target_height": 1536.0}},
		{"lanczos", map[string]any{"enable": true, "upscaler": "lanczos"}, map[string]any{"upscaler": "Lanczos"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			st, _, _ := e.run(t, txt(map[string]any{"prompt": "p", "hires": tc.hires}))
			require.Equal(t, statusCompleted, st["status"], st)
			hr := sub(t, e.sd.imgGenBodies()[0], "hires")
			assert.Equal(t, true, hr["enabled"])
			for k, v := range tc.want {
				assert.Equal(t, v, hr[k], k)
			}
		})
	}
}

func TestTxt2Img_NoHiresWhenDisabled(t *testing.T) {
	e := newEnv(t)
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p", "hires": map[string]any{"enable": false, "steps": 12}}))
	require.Equal(t, statusCompleted, st["status"], st)
	_, present := e.sd.imgGenBodies()[0]["hires"]
	assert.False(t, present)
}

func TestGeneration_ClipSkipDefaultNotSent(t *testing.T) {
	cases := []struct {
		name     string
		clipSkip any
		want     any
	}{
		{"absent", nil, nil},
		{"zero", 0, nil},
		{"one", 1, nil},
		{"two", 2, float64(2)},
	}
	for _, kind := range []string{"txt2img", "img2img"} {
		for _, tc := range cases {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				e := newEnv(t)
				p := map[string]any{"prompt": "a cat", "seed": 1}
				if tc.clipSkip != nil {
					p["clip_skip"] = tc.clipSkip
				}
				if kind == "img2img" {
					p["init_image"] = pngB64(t, 8, 8)
				}
				st, _, _ := e.run(t, jobBody(kind, model("sdxl_base.safetensors"), p))
				require.Equal(t, statusCompleted, st["status"], st)
				got, present := e.sd.imgGenBodies()[0]["clip_skip"]
				if tc.want == nil {
					assert.False(t, present, "clip_skip must not be sent, got %v", got)
				} else {
					assert.Equal(t, tc.want, got)
				}
			})
		}
	}
}

func TestImg2Img_Mapping(t *testing.T) {
	cases := []struct {
		name         string
		kleinRef     bool
		strength     any
		wantStrength float64
	}{
		{"strength from denoising", false, 0.4, 0.4},
		{"default strength", false, nil, 0.75},
		{"klein reference", true, 0.6, 0.6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			init := pngB64(t, 8, 8)
			p := map[string]any{"prompt": "edit", "seed": 9, "init_image": init, "mask": ""}
			if tc.strength != nil {
				p["denoising_strength"] = tc.strength
			}
			m := model("sdxl_base.safetensors")
			m["klein_reference"] = tc.kleinRef
			st, imgs, info := e.run(t, jobBody("img2img", m, p))
			require.Equal(t, statusCompleted, st["status"], st)
			b := e.sd.imgGenBodies()[0]
			assert.Equal(t, init, b["init_image"])
			assert.EqualValues(t, tc.wantStrength, b["strength"])
			_, hasMask := b["mask_image"]
			assert.False(t, hasMask)
			if tc.kleinRef {
				assert.Equal(t, []any{init}, b["ref_images"])
			} else {
				_, present := b["ref_images"]
				assert.False(t, present)
			}
			assert.Len(t, imgs, 1)
			assert.EqualValues(t, 9, info["seed"])
		})
	}
}

func TestImg2Img_MossReference(t *testing.T) {
	e := newEnv(t)
	init, ref := pngB64(t, 8, 8), pngB64(t, 8, 8)
	m := model("sdxl_base.safetensors")
	m["moss_reference"] = true
	st, imgs, _ := e.run(t, jobBody("img2img", m, map[string]any{"prompt": "edit", "init_image": init, "ref_image": ref}))
	require.Equal(t, statusCompleted, st["status"], st)
	b := e.sd.imgGenBodies()[0]
	assert.Equal(t, init, b["init_image"])
	assert.Equal(t, []any{init, ref}, b["ref_images"])
	assert.Len(t, imgs, 1)
}

func TestImg2Img_RefImageNeedsReferenceFlag(t *testing.T) {
	e := newEnv(t)
	m := model("sdxl_base.safetensors")
	code, body := e.submit(t, jobBody("img2img", m, map[string]any{"prompt": "edit", "init_image": pngB64(t, 8, 8), "ref_image": pngB64(t, 8, 8)}))
	require.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, sub(t, body, "error")["message"], "moss_reference")
	assert.Empty(t, e.sd.imgGenBodies())
}

func TestGeneration_ServerCrashFailsJob(t *testing.T) {
	e := newEnv(t)
	e.sd.hold.Store(true)
	code, st := e.submit(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, http.StatusAccepted, code, st)
	require.Eventually(t, func() bool { return len(e.sd.imgGenBodies()) == 1 }, 2*time.Second, 5*time.Millisecond)
	e.sd.set(func(f *fakeSD) { f.crash = true })
	st = e.wait(t, st["id"].(string))
	assert.Equal(t, statusFailed, st["status"])
	assert.Equal(t, "sd_failed", sub(t, st, "error")["code"])
}

func TestGeneration_ServerDownFailsJob(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.sd.srv.Close()
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	assert.Equal(t, statusFailed, st["status"])
	assert.NotEmpty(t, sub(t, st, "error")["message"])
}

func TestUpscaleJob(t *testing.T) {
	cases := []struct {
		name         string
		upscaler     string
		scale        float64
		wantW, wantH int
		wantUpscales int
	}{
		{"model upscaler resized to x2", "RealESRGAN_x4plus", 2, 16, 12, 1},
		{"model upscaler x4", "RealESRGAN_x4plus", 4, 32, 24, 1},
		{"lanczos local", "lanczos", 2, 16, 12, 0},
		{"nearest local", "nearest", 3, 24, 18, 0},
		{"empty means lanczos", "", 2, 16, 12, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			src := pngB64(t, 8, 6)
			st, imgs, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": src, "upscaler": tc.upscaler, "scale": tc.scale}))
			require.Equal(t, statusCompleted, st["status"], st)
			require.Len(t, imgs, 1)
			w, h := imageSize(t, imgs[0])
			assert.Equal(t, tc.wantW, w)
			assert.Equal(t, tc.wantH, h)
			var ups []map[string]any
			e.sd.set(func(f *fakeSD) { ups = append(ups, f.upscales...) })
			require.Len(t, ups, tc.wantUpscales)
			if tc.wantUpscales > 0 {
				assert.Equal(t, tc.upscaler, ups[0]["upscaler"])
				assert.Equal(t, src, ups[0]["image"])
			}
			assert.Empty(t, e.rs.Calls())
		})
	}
}

func TestUpscaleJob_RouteGoneRunsDGL(t *testing.T) {
	e := newEnv(t)
	e.sd.set(func(f *fakeSD) { f.upscale404.Store(true) })
	src := pngB64(t, 8, 6)
	st, imgs, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": src, "upscaler": "RealESRGAN_x4plus", "scale": 4}))
	require.Equal(t, statusCompleted, st["status"], st)
	require.Len(t, imgs, 1)
	w, h := imageSize(t, imgs[0])
	assert.Equal(t, 32, w)
	assert.Equal(t, 24, h)
	e.sd.set(func(f *fakeSD) {
		assert.Empty(t, f.upscales, "the route is gone: nothing reaches it after the 404")
		require.Len(t, f.dglJobs, 1)
		in := f.dglJobs[0]["inputs"].(map[string]struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		})
		assert.Len(t, in, 1, "the picture is the only named input")
		assert.Equal(t, "bytes", in["image_data"].Type)
		assert.Equal(t, src, in["image_data"].Value)
		src0 := f.dglJobs[0]["source"].(string)
		assert.Contains(t, src0, `load_upscaler("`+filepath.Join(e.cfg.UpscalerDir, "RealESRGAN_x4plus.pth")+`")`, "the upscaler path is a literal in the script")
		assert.Contains(t, src0, "image::decode(image_data)")
		assert.Contains(t, src0, `image::encode(output, format = "png")`)
	})
	e.f.mu.Lock()
	byDGL := e.f.cfg.UpscaleByDGL
	e.f.mu.Unlock()
	assert.True(t, byDGL, "route missing: later upscales go to DGL without probing")

	_, imgs, _ = e.run(t, jobBody("upscale", nil, map[string]any{"image": src, "upscaler": "RealESRGAN_x4plus", "scale": 4}))
	require.Len(t, imgs, 1)
	e.sd.set(func(f *fakeSD) { assert.Len(t, f.dglJobs, 2) })
	assert.Empty(t, e.rs.Calls(), "an upscale never restarts the engine")
}

func TestUpscaleJob_RouteGoneScaleOver4RepeatsInDGL(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.UpscaleByDGL = true })
	src := pngB64(t, 8, 6)
	st, imgs, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": src, "upscaler": "RealESRGAN_x4plus", "scale": 8}))
	require.Equal(t, statusCompleted, st["status"], st)
	require.Len(t, imgs, 1)
	w, h := imageSize(t, imgs[0])
	assert.Equal(t, 64, w, "two passes: x4 then x4, resized to the asked x8")
	assert.Equal(t, 48, h)
	e.sd.set(func(f *fakeSD) { assert.Len(t, f.dglJobs, 2, "repeats: the second pass takes the first result") })
}

func TestUpscaleJob_RouteGoneEngineWithoutDGLInputs(t *testing.T) {
	e := newEnv(t)
	e.sd.set(func(f *fakeSD) { f.upscale404.Store(true); f.dglNoInputs.Store(true) })
	st, _, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": pngB64(t, 8, 6), "upscaler": "RealESRGAN_x4plus", "scale": 2}))
	require.Equal(t, statusFailed, st["status"], st)
	msg := st["error"].(map[string]any)["message"].(string)
	assert.Contains(t, msg, "neither the upscale route nor named DGL inputs")
	assert.Contains(t, msg, "update the engine")
}

func TestUpscaleJob_LocalScalersNeverTouchTheRoute(t *testing.T) {
	e := newEnv(t)
	e.sd.set(func(f *fakeSD) { f.upscale404.Store(true) })
	for _, name := range []string{"lanczos", "nearest", ""} {
		st, imgs, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": pngB64(t, 8, 6), "upscaler": name, "scale": 2}))
		require.Equal(t, statusCompleted, st["status"], st)
		require.Len(t, imgs, 1)
	}
	e.sd.set(func(f *fakeSD) {
		assert.Empty(t, f.dglJobs)
		assert.Empty(t, f.upscales)
	})
	e.f.mu.Lock()
	byDGL := e.f.cfg.UpscaleByDGL
	e.f.mu.Unlock()
	assert.False(t, byDGL, "built-in scalers do not probe the route")
}

func TestUpscaleJob_RouteGoneFlattensAlpha(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.UpscaleByDGL = true })
	src := rgbaB64(t, 8, 6)
	assert.Equal(t, byte(6), pngColorType(t, src), "the source carries an alpha channel")
	st, imgs, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": src, "upscaler": "RealESRGAN_x4plus", "scale": 2}))
	require.Equal(t, statusCompleted, st["status"], st)
	require.Len(t, imgs, 1)
	e.sd.set(func(f *fakeSD) {
		require.Len(t, f.dglJobs, 1)
		in := f.dglJobs[0]["inputs"].(map[string]struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		})
		assert.Equal(t, byte(2), pngColorType(t, in["image_data"].Value), "the engine gets an RGB picture: its upscale() refuses alpha")
	})
	w, h := imageSize(t, imgs[0])
	assert.Equal(t, 16, w)
	assert.Equal(t, 12, h)
}

func TestUpscaleJob_RouteGoneKeepsRGBAsIs(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.UpscaleByDGL = true })
	src := pngB64(t, 8, 6)
	st, _, _ := e.run(t, jobBody("upscale", nil, map[string]any{"image": src, "upscaler": "RealESRGAN_x4plus", "scale": 2}))
	require.Equal(t, statusCompleted, st["status"], st)
	e.sd.set(func(f *fakeSD) {
		require.Len(t, f.dglJobs, 1)
		in := f.dglJobs[0]["inputs"].(map[string]struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		})
		assert.Equal(t, src, in["image_data"].Value, "an RGB picture goes to the engine untouched")
	})
}

func TestLoadTimeoutDoesNotRestartAgain(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.rs.setHook(func() { e.sd.set(func(f *fakeSD) { f.notReady = 1 << 30 }) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusFailed, st["status"], st)
	e.sd.set(func(f *fakeSD) { f.notReady = 0 })
	st, _, _ = e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	assert.Len(t, e.rs.Calls(), 1)
}

func (f *fakeSD) handleUnload(w http.ResponseWriter, r *http.Request) {
	f.unloadCalls.Add(1)
	if f.unload404.Load() {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func TestComputeFailedRetriesOnceWithOffload(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.sd.set(func(f *fakeSD) { f.computeFails.Store(1) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	calls := e.rs.Calls()
	require.GreaterOrEqual(t, len(calls), 2)
	last := calls[len(calls)-1]
	assert.Contains(t, last, "--offload-to-cpu", "retry restarts the engine with offload: %v", last)
	e.f.mu.Lock()
	off := e.f.cfg.Offloaded
	e.f.mu.Unlock()
	assert.True(t, off["sdxl_base.safetensors"], off)
	e.sd.set(func(f *fakeSD) { assert.Len(t, f.bodies, 2, "one retry") })
}

func TestComputeFailedTwiceWithOffloadFails(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.sd.set(func(f *fakeSD) { f.computeFails.Store(5) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusFailed, st["status"], st)
	e.sd.set(func(f *fakeSD) { assert.Len(t, f.bodies, 2, "no second retry") })
}

func TestUnloadResetsOffload(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.sd.set(func(f *fakeSD) { f.computeFails.Store(1) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	rec := e.do(t, http.MethodPost, "/unload", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	e.f.mu.Lock()
	off := e.f.cfg.Offloaded
	e.f.mu.Unlock()
	assert.False(t, off["sdxl_base.safetensors"], off)
}

func TestUnloadNotFoundRestartsServer(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.rs.setHook(func() { e.sd.set(func(f *fakeSD) { f.unload404.Store(true) }) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	rec := e.do(t, http.MethodPost, "/unload", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 2, len(e.rs.Calls()), "sd-server restarted with base args to unload")
	e.f.mu.Lock()
	loaded, args, byRestart := e.f.loadedName, e.f.args, e.f.cfg.UnloadByRestart
	e.f.mu.Unlock()
	assert.Empty(t, loaded)
	assert.Nil(t, args)
	assert.True(t, byRestart, "route missing: later unloads skip the probe")
	rec = e.do(t, http.MethodPost, "/unload", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 2, len(e.rs.Calls()), "nothing loaded: no second restart")
}

func TestUnloadRoutePresentDoesNotRestart(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	rec := e.do(t, http.MethodPost, "/unload", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, len(e.rs.Calls()), "only the model load, no restart for unload")
	e.f.mu.Lock()
	byRestart := e.f.cfg.UnloadByRestart
	e.f.mu.Unlock()
	assert.False(t, byRestart)
}

func TestUnloadClearsPendingLoad(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.rs.setHook(func() { e.sd.set(func(f *fakeSD) { f.notReady = 1 << 30 }) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusFailed, st["status"], st)
	e.sd.set(func(f *fakeSD) { f.notReady = 0 })
	require.Equal(t, http.StatusOK, e.do(t, http.MethodPost, "/unload", nil).Code)
	e.rs.setHook(nil)
	st, _, _ = e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	assert.Len(t, e.rs.Calls(), 2)
}

type deadRestarter struct{ fakeRestarter }

func (*deadRestarter) Alive() bool { return false }

func TestLoadRestartsWhenProcessDied(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	rs := &deadRestarter{}
	rs.setHook(func() { e.sd.set(func(f *fakeSD) { f.notReady = 1 << 30 }) })
	e.f = New(e.cfg, rs, nil)
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusFailed, st["status"], st)
	rs.setHook(func() { e.sd.set(func(f *fakeSD) { f.notReady = 0 }) })
	st, _, _ = e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	assert.Len(t, rs.Calls(), 2)
}

func TestUnloadConflictWhileGenerating(t *testing.T) {
	e := newEnv(t)
	e.sd.hold.Store(true)
	code, st := e.submit(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, http.StatusAccepted, code)
	require.Eventually(t, func() bool { return len(e.sd.imgGenBodies()) == 1 }, 2*time.Second, 5*time.Millisecond)
	rec := e.do(t, http.MethodPost, "/unload", nil)
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	e.sd.hold.Store(false)
	assert.Equal(t, statusCompleted, e.wait(t, st["id"].(string))["status"])
}

func TestInMemoryJobsWithoutJobsDir(t *testing.T) {
	e := newEnv(t)
	st, imgs, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	assert.Len(t, imgs, 1)
	assert.Equal(t, http.StatusNotFound, e.do(t, http.MethodGet, "/jobs/"+st["id"].(string)+"/x", nil).Code)
}

func TestUnloadModelWaitsForGenerationAndHonoursContext(t *testing.T) {
	e := newEnv(t)
	e.sd.hold.Store(true)
	code, st := e.submit(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, http.StatusAccepted, code)
	require.Eventually(t, func() bool { return len(e.sd.imgGenBodies()) == 1 }, 2*time.Second, 5*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, e.f.UnloadModel(ctx), context.DeadlineExceeded)

	done := make(chan error, 1)
	go func() { done <- e.f.UnloadModel(context.Background()) }()
	e.sd.hold.Store(false)
	assert.Equal(t, statusCompleted, e.wait(t, st["id"].(string))["status"])
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("UnloadModel did not return after generation finished")
	}
}

func TestOffloadIsPerCheckpoint(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 50 * time.Millisecond })
	e.sd.set(func(f *fakeSD) { f.computeFails.Store(1) })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	// another model (the anatomy check's Klein) — must NOT get the flag:
	// offload that helps one model aborts another at the VAE decode
	st, _, _ = e.run(t, jobBody("txt2img", model("flux1-dev.gguf"), map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	calls := e.rs.Calls()
	assert.NotContains(t, calls[len(calls)-1], "--offload-to-cpu", "other model runs without offload")
	// back to the first model — the flag is still there for it
	st, _, _ = e.run(t, txt(map[string]any{"prompt": "p"}))
	require.Equal(t, statusCompleted, st["status"], st)
	calls = e.rs.Calls()
	assert.Contains(t, calls[len(calls)-1], "--offload-to-cpu", "own model keeps the flag across the switch: %v", calls[len(calls)-1])
}

func TestEngineCrashRetriesOnce(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 2 * time.Second; c.PollInterval = 5 * time.Millisecond })
	// the first restart is the model load before the job; the engine crashes
	// under the job, and the second restart (the retry) brings it back
	restarts := 0
	e.rs.setHook(func() {
		restarts++
		if restarts >= 2 {
			e.sd.set(func(f *fakeSD) { f.crash = false })
		}
	})
	e.sd.set(func(f *fakeSD) { f.crash = true })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	assert.Equal(t, statusCompleted, st["status"], "retry after the engine restart completes: %v", st)
	e.sd.set(func(f *fakeSD) { assert.Len(t, f.bodies, 2, "one submit, one retry") })
}

func TestEngineCrashTwiceStillFails(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 2 * time.Second; c.PollInterval = 5 * time.Millisecond })
	e.sd.set(func(f *fakeSD) { f.crash = true })
	st, _, _ := e.run(t, txt(map[string]any{"prompt": "p"}))
	assert.Equal(t, statusFailed, st["status"], st)
	e.sd.set(func(f *fakeSD) { assert.Len(t, f.bodies, 2, "no second retry") })
}

func TestShrinkSize(t *testing.T) {
	tests := []struct{ w, h, nw, nh int }{
		{1024, 1536, 768, 1152},
		{832, 1216, 624, 912},
		{512, 512, 384, 384},
		{16, 16, 16, 16},
		{0, 0, 0, 0},
	}
	for _, tt := range tests {
		nw, nh := shrinkSize(tt.w, tt.h)
		assert.Equal(t, tt.nw, nw, "w for %dx%d", tt.w, tt.h)
		assert.Equal(t, tt.nh, nh, "h for %dx%d", tt.w, tt.h)
	}
}

func TestEngineCrashRetryShrinksFrame(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.ReadyTimeout = 2 * time.Second; c.PollInterval = 5 * time.Millisecond })
	restarts := 0
	e.rs.setHook(func() {
		restarts++
		if restarts >= 2 {
			e.sd.set(func(f *fakeSD) { f.crash = false })
		}
	})
	e.sd.set(func(f *fakeSD) { f.crash = true })
	st, imgs, info := e.run(t, jobBody("txt2img", model("sdxl_base.safetensors"), map[string]any{"prompt": "p", "width": 1024, "height": 1536}))
	require.Equal(t, statusCompleted, st["status"], st)
	_ = imgs
	require.NotNil(t, info)
	assert.Equal(t, float64(768), info["width"], "retry ran at the shrunk size: %v", info)
	assert.Equal(t, float64(1152), info["height"])
}

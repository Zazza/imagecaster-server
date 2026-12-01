package sdcpp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const previewContractWait = 3 * time.Second

type previewContractNative struct {
	mu      sync.Mutex
	stage   string
	pass    int
	step    int
	frame   map[string]any
	request map[string]any
}

func previewContractEnv(t *testing.T, supported bool, advertised ...[]string) (*jcEnv, *previewContractNative) {
	t.Helper()
	e := newJcEnv(t, func(c *Config) { c.JobsDir = jcJobsDir(t) })
	n := &previewContractNative{stage: "sampling", pass: 1, step: 1}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/sdcpp/v1/capabilities":
			modes := []string{"none"}
			if supported {
				modes = append(modes, "vae")
			}
			if len(advertised) > 0 {
				modes = advertised[0]
			}
			jcWrite(w, http.StatusOK, map[string]any{"preview_modes": modes})
		case r.Method == http.MethodPost && r.URL.Path == "/sdcpp/v1/img_gen":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			n.mu.Lock()
			n.request = body
			n.mu.Unlock()
			jcWrite(w, http.StatusAccepted, map[string]any{"id": "preview-native", "status": "queued"})
		case r.Method == http.MethodGet && r.URL.Path == "/sdcpp/v1/jobs/preview-native":
			n.mu.Lock()
			defer n.mu.Unlock()
			jcWrite(w, http.StatusOK, map[string]any{"id": "preview-native", "status": "generating", "progress": map[string]any{"stage": n.stage, "pass": n.pass, "completed": n.step, "total": 10, "unit": "steps"}, "preview": n.frame})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			jcWrite(w, http.StatusOK, map[string]any{})
		default:
			e.sd.srv.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	e.cfg.BaseURL = srv.URL
	e.f = New(e.cfg, e.rs, e.mem)
	return e, n
}

func previewContractFrame(id, pass, step int, b64 string) map[string]any {
	return map[string]any{"pass": pass, "step": step, "total_steps": 10, "b64_json": b64}
}

func previewContractWaitFrame(t *testing.T, f *Facade, id string, want int) map[string]any {
	t.Helper()
	var got map[string]any
	require.Eventually(t, func() bool {
		st := jcStatus(t, f, id)
		got, _ = st["preview"].(map[string]any)
		return got != nil && got["frame_id"] == float64(want)
	}, previewContractWait, time.Millisecond)
	return got
}

func TestPreviewContract_CapabilityControlsNativeRequest(t *testing.T) {
	cases := []struct {
		name      string
		modes     []string
		available bool
	}{
		{name: "none", modes: []string{"none"}},
		{name: "projection_only", modes: []string{"none", "proj"}},
		{name: "vae_only", modes: []string{"none", "vae"}, available: true},
		{name: "vae_and_projection", modes: []string{"none", "proj", "vae"}, available: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, n := previewContractEnv(t, tc.available, tc.modes)
			id := jcID(jcSubmit(t, e.f, jcTxt("test", "", "sdxl_base.safetensors", "preview"), http.StatusAccepted))
			defer jcDo(t, e.f, http.MethodPost, "/jobs/"+id+"/cancel", nil)
			require.Eventually(t, func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.request != nil }, previewContractWait, time.Millisecond)
			n.mu.Lock()
			mode := n.request["preview"]
			interval := n.request["preview_interval"]
			n.mu.Unlock()
			if tc.available {
				require.Equal(t, "vae", mode)
				require.Equal(t, float64(1), interval)
			} else {
				require.Equal(t, "none", mode)
			}
			st := jcStatus(t, e.f, id)
			require.Equal(t, tc.available, st["preview_available"])
			require.Nil(t, st["preview"])
		})
	}
}

func TestPreviewContract_FullResolutionDecodedFrame(t *testing.T) {
	const width, height = 1024, 1536
	const formerPreviewByteLimit = 2 << 20
	pixels := image.NewNRGBA(image.Rect(0, 0, width, height))
	rng := rand.New(rand.NewSource(1))
	_, err := rng.Read(pixels.Pix)
	require.NoError(t, err)
	for i := 3; i < len(pixels.Pix); i += 4 {
		pixels.Pix[i] = 255
	}
	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, pixels))
	frame := base64.StdEncoding.EncodeToString(encoded.Bytes())
	require.Greater(t, len(frame), formerPreviewByteLimit, "fixture must exercise full decoded frame beyond the old cap")
	e, n := previewContractEnv(t, true)
	n.frame = previewContractFrame(1, 1, 1, frame)
	id := jcID(jcSubmit(t, e.f, jcTxt("test", "", "sdxl_base.safetensors", "preview"), http.StatusAccepted))
	defer jcDo(t, e.f, http.MethodPost, "/jobs/"+id+"/cancel", nil)
	got := previewContractWaitFrame(t, e.f, id, 1)
	require.Equal(t, frame, got["b64_json"])
	disk, err := os.ReadFile(filepath.Join(e.cfg.JobsDir, id, "job.json"))
	require.NoError(t, err)
	require.NotContains(t, string(disk), frame)
	require.NotContains(t, string(disk), "b64_json")
}

func TestPreviewContract_LatestFrameSameStepAndStageClear(t *testing.T) {
	e, n := previewContractEnv(t, true)
	first := jcPNG(8, 8)
	n.frame = previewContractFrame(1, 1, 1, first)
	id := jcID(jcSubmit(t, e.f, jcTxt("test", "", "sdxl_base.safetensors", "preview"), http.StatusAccepted))
	defer jcDo(t, e.f, http.MethodPost, "/jobs/"+id+"/cancel", nil)
	got := previewContractWaitFrame(t, e.f, id, 1)
	require.Equal(t, first, got["b64_json"])
	second := jcPNG(9, 9)
	n.mu.Lock()
	n.frame = previewContractFrame(2, 1, 1, second)
	n.mu.Unlock()
	got = previewContractWaitFrame(t, e.f, id, 2)
	require.Equal(t, second, got["b64_json"], "same sampling step may deliver a newer frame")
	disk, err := os.ReadFile(filepath.Join(e.cfg.JobsDir, id, "job.json"))
	require.NoError(t, err)
	require.NotContains(t, string(disk), second, "live preview must never persist")
	n.mu.Lock()
	n.stage = "encoding"
	n.mu.Unlock()
	require.Eventually(t, func() bool { return jcStatus(t, e.f, id)["preview"] == nil }, previewContractWait, time.Millisecond)
}

func TestPreviewContract_RejectsOversizeAndStalePass(t *testing.T) {
	e, n := previewContractEnv(t, true)
	n.frame = previewContractFrame(1, 1, 1, jcPNG(8, 8))
	id := jcID(jcSubmit(t, e.f, jcTxt("test", "", "sdxl_base.safetensors", "preview"), http.StatusAccepted))
	defer jcDo(t, e.f, http.MethodPost, "/jobs/"+id+"/cancel", nil)
	previewContractWaitFrame(t, e.f, id, 1)
	n.mu.Lock()
	n.pass = 2
	n.step = 2
	n.mu.Unlock()
	require.Eventually(t, func() bool {
		st := jcStatus(t, e.f, id)
		progress, _ := st["progress"].(map[string]any)
		return progress["step"] == float64(2) && st["preview"] == nil
	}, previewContractWait, time.Millisecond, "old pass preview must disappear")
	const beyondNativeImageSide = 8193
	n.mu.Lock()
	n.frame = previewContractFrame(2, 2, 2, jcPNG(beyondNativeImageSide, 1))
	n.step = 3
	n.mu.Unlock()
	require.Eventually(t, func() bool {
		st := jcStatus(t, e.f, id)
		progress, _ := st["progress"].(map[string]any)
		return progress["step"] == float64(3) && st["preview"] == nil
	}, previewContractWait, time.Millisecond, "oversized preview must not reach clients")
	rec := jcDo(t, e.f, http.MethodPost, "/jobs/"+id+"/cancel", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	st := jcWaitStatus(t, e.f, id, "cancelled")
	require.Nil(t, st["preview"])
}

func TestPreviewContract_DisabledPreferenceSkipsIntermediateDecode(t *testing.T) {
	e, n := previewContractEnv(t, true)
	body := jcTxt("test", "", "sdxl_base.safetensors", "preview-disabled")
	params := body["params"].(map[string]any)
	params["live_preview"] = false
	id := jcID(jcSubmit(t, e.f, body, http.StatusAccepted))
	defer jcDo(t, e.f, http.MethodPost, "/jobs/"+id+"/cancel", nil)
	require.Eventually(t, func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.request != nil }, previewContractWait, time.Millisecond)
	n.mu.Lock()
	mode := n.request["preview"]
	_, interval := n.request["preview_interval"]
	n.mu.Unlock()
	require.Equal(t, "none", mode)
	require.False(t, interval)
	st := jcStatus(t, e.f, id)
	require.Equal(t, true, st["preview_disabled"])
	require.Equal(t, false, st["preview_available"])
	require.Nil(t, st["preview"])
}

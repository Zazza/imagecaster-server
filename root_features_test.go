package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"imagecaster-server/config"
)

func TestRootReportsFeatures(t *testing.T) {
	cases := []struct {
		name     string
		activeSD string
		kind     string
		llm      string
		facade   bool
		train    bool
		face     bool
		want     []string
	}{
		{"new engines", "sdcpp", config.KindSDCpp, config.LLMLlamaCpp, true, false, false, []string{"sdcpp", "sd_jobs", "sd_cache", "llamacpp", "person_without_lora", "download_stream"}},
		{"old active_llm ollama value", "sdcpp", config.KindSDCpp, "ollama", true, false, false, []string{"sdcpp", "sd_jobs", "sd_cache", "llamacpp", "person_without_lora", "download_stream"}},
		{"no llama.cpp facade", "sdcpp", config.KindSDCpp, config.LLMLlamaCpp, false, false, false, []string{"sdcpp", "sd_jobs", "sd_cache", "person_without_lora", "download_stream"}},
		{"unknown active backend", "nope", "", config.LLMLlamaCpp, true, false, false, []string{"llamacpp", "person_without_lora", "download_stream"}},
		{"trainer installed", "sdcpp", config.KindSDCpp, config.LLMLlamaCpp, true, true, false, []string{"sdcpp", "sd_jobs", "sd_cache", "llamacpp", "lora_train", "person_without_lora", "download_stream"}},
		{"face swap ready", "sdcpp", config.KindSDCpp, config.LLMLlamaCpp, true, true, true, []string{"sdcpp", "sd_jobs", "sd_cache", "llamacpp", "lora_train", "face_swap", "person_without_lora", "download_stream"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandlers()
			h.config.ActiveSD = tc.activeSD
			h.config.ActiveLLM = tc.llm
			if tc.facade {
				h.llmRunning = func() []string { return nil }
			}
			h.trainAvailable = func() bool { return tc.train }
			h.faceSwapAvailable = func() bool { return tc.face }
			h.config.Backends = map[string]config.BackendConfig{"sdcpp": {Kind: config.KindSDCpp}}
			rec := httptest.NewRecorder()
			h.handleRoot(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			var body struct {
				Name     string   `json:"name"`
				Version  string   `json:"version"`
				Features []string `json:"features"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, "Imagecaster Server", body.Name)
			assert.Equal(t, version, body.Version)
			assert.Equal(t, tc.want, body.Features)
		})
	}
}

func TestRootUnknownPathNotFound(t *testing.T) {
	h := newTestHandlers()
	rec := httptest.NewRecorder()
	h.handleRoot(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

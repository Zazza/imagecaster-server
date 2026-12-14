package train

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingExec struct {
	mu       sync.Mutex
	name     string
	args     []string
	scriptOK bool
	loraOK   bool
	err      error
}

func (r *recordingExec) RunCommand(ctx context.Context, name string, args ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.name, r.args = name, args
	if len(args) == 2 {
		if st, err := os.Stat(args[0]); err == nil && !st.IsDir() {
			r.scriptOK = true
		}
		if st, err := os.Stat(args[1]); err == nil && !st.IsDir() {
			r.loraOK = true
		}
	}
	return r.err
}

func (r *recordingExec) called() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.name != ""
}

func runQwenStyleJob(t *testing.T, e *env, name, base string) jobView {
	t.Helper()
	fields := map[string]string{"name": name, "gender": "woman", "client": testClient, "base": base}
	rec := e.post(fields, photos(t, 10))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	job := decodeJob(t, rec)
	e.waitStarted()
	e.finishRun(runResult{writeOutput: true})
	return e.waitStatus(job.ID(), statusCompleted)
}

func TestRemap_QwenLoraAfterInstall(t *testing.T) {
	e := startEnv(t, configWith(t, qwenImage), nil)
	rec := &recordingExec{}
	e.m.exec = rec

	runQwenStyleJob(t, e, "vera", qwenImage)

	require.True(t, rec.called(), "remap must run for a qwen job")
	assert.Equal(t, e.cfg.Python, rec.name)
	require.Len(t, rec.args, 2)
	script := filepath.Join(e.cfg.LoraDir, remapScriptName)
	assert.Equal(t, script, rec.args[0])
	assert.Equal(t, e.loraPath("vera"), rec.args[1])
	assert.True(t, rec.scriptOK, "embedded remap script must be written before the call")
	assert.True(t, rec.loraOK, "remap must run after the LoRA file is installed")
	assert.NoFileExists(t, script, "remap script is cleaned up after the run")
}

func TestRemap_FailureKeepsJobCompleted(t *testing.T) {
	e := startEnv(t, configWith(t, qwenImage), nil)
	e.m.exec = &recordingExec{err: errors.New("safetensors decode failed")}

	got := runQwenStyleJob(t, e, "vera", qwenImage)

	assert.Nil(t, got.Error)
	assert.FileExists(t, e.loraPath("vera"))
}

func TestRemap_SkipsOtherBases(t *testing.T) {
	for _, base := range []string{zImage, moss, sdxl, flux2} {
		t.Run(base, func(t *testing.T) {
			e := startEnv(t, configWith(t, base), nil)
			rec := &recordingExec{}
			e.m.exec = rec

			runQwenStyleJob(t, e, "vera", base)

			assert.False(t, rec.called(), "remap must not run for base %s", base)
		})
	}
}

func TestRemap_ScriptIsEmbedded(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("launcher", remapScriptName))
	require.NoError(t, err)
	assert.Equal(t, data, []byte(remapScript))
	assert.NotEmpty(t, remapScript)
}

//go:build unix

package train

// Тесты написаны до реализации (план «инсталлятор ставит ai-toolkit», шаги 3 и 5).
// Ожидаемый от реализации контракт:
//   train.Config: поля DefaultPython, DefaultToolkitDir (train_wire.go кладёт их из cfg.DataDir)
//   Manager: методы effectivePython() string и effectiveToolkit() string —
//     ручные cfg.Python/ToolkitDir приоритетны, иначе дефолтные пути
//   func DefaultPythonFor(dataDir, goos string) string  // <data>/train/venv-<goos>{/bin/python|\Scripts\python.exe}
//   func DefaultToolkitFor(dataDir, goos string) string // <data>/train/ai-toolkit-<goos>
//   NewProcessRunner(python, toolkitDir string, defaults ...string) — пустые python/toolkitDir
//     разрешаются лениво при Run из defaults; прежние вызовы с двумя аргументами не меняются

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type noopRunner struct{}

func (noopRunner) Run(context.Context, RunSpec, func(int, int)) error { return nil }

func detectManager(t *testing.T, cfg Config) *Manager {
	t.Helper()
	m, err := New(cfg, noopRunner{}, nil)
	require.NoError(t, err)
	t.Cleanup(m.Close)
	return m
}

func detectCfg(t *testing.T) (Config, string) {
	t.Helper()
	data := t.TempDir()
	cfg := Config{
		DefaultPython:     DefaultPythonFor(data, runtime.GOOS),
		DefaultToolkitDir: DefaultToolkitFor(data, runtime.GOOS),
		JobsDir:           filepath.Join(data, "trainjobs"),
		LoraDir:           filepath.Join(data, "loras"),
		Steps:             10,
	}
	return cfg, data
}

func installDetectFiles(t *testing.T, data string) {
	t.Helper()
	py := DefaultPythonFor(data, runtime.GOOS)
	require.NoError(t, os.MkdirAll(filepath.Dir(py), 0o755))
	require.NoError(t, os.WriteFile(py, []byte("#!/bin/sh\nexit 0\n"), 0o755))
	toolkit := DefaultToolkitFor(data, runtime.GOOS)
	require.NoError(t, os.MkdirAll(toolkit, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(toolkit, "run.py"), []byte("print('x')\n"), 0o644))
}

func TestDefaultTrainPathsFollowPlatform(t *testing.T) {
	assert.Equal(t, filepath.Join("d", "train", "venv-linux", "bin", "python"), DefaultPythonFor("d", "linux"))
	assert.Equal(t, filepath.Join("d", "train", "venv-windows", "Scripts", "python.exe"), DefaultPythonFor("d", "windows"))
	assert.Equal(t, filepath.Join("d", "train", "ai-toolkit-linux"), DefaultToolkitFor("d", "linux"))
	assert.Equal(t, filepath.Join("d", "train", "ai-toolkit-windows"), DefaultToolkitFor("d", "windows"))
}

func TestManualTrainSectionWins(t *testing.T) {
	cfg, data := detectCfg(t)
	cfg.Python = "/manual/python"
	cfg.ToolkitDir = "/manual/ai-toolkit"
	m := detectManager(t, cfg)
	assert.Equal(t, "/manual/python", m.effectivePython(), "a filled-in train section keeps its own python (184)")
	assert.Equal(t, "/manual/ai-toolkit", m.effectiveToolkit())
	assert.NotEqual(t, DefaultPythonFor(data, runtime.GOOS), m.effectivePython())
}

func TestTrainDefaultsWhenSectionEmpty(t *testing.T) {
	cfg, data := detectCfg(t)
	m := detectManager(t, cfg)
	assert.Equal(t, filepath.Join(data, "train", "venv-"+runtime.GOOS, "bin", "python"), m.effectivePython())
	assert.Equal(t, filepath.Join(data, "train", "ai-toolkit-"+runtime.GOOS), m.effectiveToolkit())
}

func TestAvailableTurnsOnWithoutRestart(t *testing.T) {
	cfg, data := detectCfg(t)
	m := detectManager(t, cfg)
	assert.False(t, m.Available(), "nothing is installed yet")

	toolkit := DefaultToolkitFor(data, runtime.GOOS)
	require.NoError(t, os.MkdirAll(toolkit, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(toolkit, "run.py"), []byte("print('x')\n"), 0o644))
	assert.False(t, m.Available(), "default python is still missing")

	py := DefaultPythonFor(data, runtime.GOOS)
	require.NoError(t, os.MkdirAll(filepath.Dir(py), 0o755))
	require.NoError(t, os.WriteFile(py, []byte("#!/bin/sh\nexit 0\n"), 0o755))
	assert.True(t, m.Available(), "the feature turns on without a restart once the files are there")

	require.NoError(t, os.RemoveAll(toolkit))
	assert.False(t, m.Available(), "and turns back off when the toolkit disappears")
}

func TestAvailableStillNeedsLoraDir(t *testing.T) {
	cfg, data := detectCfg(t)
	cfg.LoraDir = ""
	installDetectFiles(t, data)
	m := detectManager(t, cfg)
	assert.False(t, m.Available(), "the LoRA output dir is still required")
}

type detectFixture struct {
	python  string
	toolkit string
	argsLog string
	spec    RunSpec
}

func newDetectFixture(t *testing.T, dir string) detectFixture {
	t.Helper()
	toolkit := filepath.Join(dir, "ai-toolkit")
	require.NoError(t, os.MkdirAll(toolkit, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(toolkit, "run.py"), []byte("print('x')\n"), 0o644))
	argsLog := filepath.Join(dir, "args.log")
	script := fmt.Sprintf("#!/bin/sh\n{ echo \"$0\"; pwd; for a in \"$@\"; do echo \"$a\"; done; } > %q\n", argsLog)
	python := filepath.Join(dir, "python")
	require.NoError(t, os.WriteFile(python, []byte(script), 0o755))
	work := filepath.Join(dir, "job")
	require.NoError(t, os.MkdirAll(work, 0o755))
	return detectFixture{
		python:  python,
		toolkit: toolkit,
		argsLog: argsLog,
		spec: RunSpec{
			WorkDir:    work,
			ConfigPath: filepath.Join(work, "config.yaml"),
			LocalPath:  filepath.Join(work, "local.json"),
			Steps:      4,
		},
	}
}

func readArgsLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 6, string(data))
	return lines
}

func sameDir(t *testing.T, got, want string) bool {
	t.Helper()
	g, err := filepath.EvalSymlinks(got)
	require.NoError(t, err, got)
	w, err := filepath.EvalSymlinks(want)
	require.NoError(t, err, want)
	return g == w
}

func TestRunnerResolvesDefaultsAtRun(t *testing.T) {
	data := t.TempDir()
	defPy := DefaultPythonFor(data, runtime.GOOS)
	defToolkit := DefaultToolkitFor(data, runtime.GOOS)

	// Пути разрешаются при Run: файлы появляются уже после старта «сервера».
	r := NewProcessRunner("", "", defPy, defToolkit)

	argsLog := filepath.Join(data, "args.log")
	script := fmt.Sprintf("#!/bin/sh\n{ echo \"$0\"; pwd; for a in \"$@\"; do echo \"$a\"; done; } > %q\n", argsLog)
	require.NoError(t, os.MkdirAll(filepath.Dir(defPy), 0o755))
	require.NoError(t, os.WriteFile(defPy, []byte(script), 0o755))
	require.NoError(t, os.MkdirAll(defToolkit, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(defToolkit, "run.py"), []byte("print('x')\n"), 0o644))

	work := filepath.Join(data, "job")
	require.NoError(t, os.MkdirAll(work, 0o755))
	spec := RunSpec{WorkDir: work, ConfigPath: filepath.Join(work, "config.yaml"), LocalPath: filepath.Join(work, "local.json"), Steps: 4}

	require.NoError(t, r.Run(context.Background(), spec, func(int, int) {}))

	lines := readArgsLog(t, argsLog)
	assert.Equal(t, defPy, lines[0], "the default venv python runs the trainer")
	assert.True(t, sameDir(t, lines[1], defToolkit), "workdir is the default toolkit: %s", lines[1])
	assert.Equal(t, defToolkit, lines[3], "the default toolkit is also passed as the launcher argument")
	assert.Equal(t, []string{filepath.Join(work, "aitk_local.py"), spec.ConfigPath, spec.LocalPath}, []string{lines[2], lines[4], lines[5]})
}

func TestRunnerManualPathsWinOverDefaults(t *testing.T) {
	f := newDetectFixture(t, t.TempDir())
	defaultsDir := t.TempDir()

	r := NewProcessRunner(f.python, f.toolkit, DefaultPythonFor(defaultsDir, runtime.GOOS), DefaultToolkitFor(defaultsDir, runtime.GOOS))
	require.NoError(t, r.Run(context.Background(), f.spec, func(int, int) {}))

	lines := readArgsLog(t, f.argsLog)
	assert.Equal(t, f.python, lines[0], "manual python wins over defaults")
	assert.True(t, sameDir(t, lines[1], f.toolkit), "manual toolkit wins over defaults")
	assert.NotContains(t, strings.Join(lines, "\n"), defaultsDir)
}

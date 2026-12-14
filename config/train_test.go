package config

// Тесты написаны до реализации (план «инсталлятор ставит ai-toolkit», шаги 1 и 5).
// Ожидаемый от реализации контракт (config/train.go):
//   InstallAitk       InstallMethod = "aitk"
//   AitkProcessKey                  = "aitk"
//   AitkCommit        = "d6a18ad72da9abca3ffb67ea8e42c25764eee61a"
//   DiffusersCommit   = "c943837899b…" (40 hex)
//   TorchVersion      = "2.11.0+cu128"
//   AitkPythonVersion = "3.12"
//   MinFreeBytes      uint64 = 12 ГБ
//   func AitkSupported(goos, goarch string) bool
//   var aitkOnThisPlatform func() bool // как llamaCppOnThisPlatform
//   func aitkProcess() ProcessConfig
//   func (c *Config) ApplyAitk() — сеет компонент в load-цепочке, только in-memory,
//     существующий ключ не трогает; на чужих платформах компонент не создаётся
//   AitkDir, AitkVenvDir, AitkPythonDir, AitkWheelsDir, AitkPipCacheDir —
//     с суффиксом ОС через EngineDirFor

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setAitkPlatform(t *testing.T, supported bool) {
	t.Helper()
	prev := aitkOnThisPlatform
	aitkOnThisPlatform = func() bool { return supported }
	t.Cleanup(func() { aitkOnThisPlatform = prev })
}

func TestAitkSupportedPlatforms(t *testing.T) {
	assert.True(t, AitkSupported("windows", "amd64"))
	assert.True(t, AitkSupported("linux", "amd64"))
	assert.False(t, AitkSupported("darwin", "arm64"))
	assert.False(t, AitkSupported("darwin", "amd64"))
	assert.False(t, AitkSupported("windows", "arm64"))
	assert.False(t, AitkSupported("linux", "arm64"))
	assert.False(t, AitkSupported("freebsd", "amd64"))
}

func TestAitkSeededOnSupportedPlatform(t *testing.T) {
	setAitkPlatform(t, true)
	c := NewDefault()
	c.DataDir = "/data"
	c.ApplyAitk()

	pc, ok := c.Processes[AitkProcessKey]
	require.True(t, ok, "aitk component must be seeded in memory")
	assert.Equal(t, "AI Toolkit", pc.Name)
	assert.False(t, pc.AutoStart, "process manager must not start aitk on boot")
	assert.False(t, pc.Restart)
	assert.Empty(t, pc.Binary)
	assert.Empty(t, pc.ProxyPath, "no HTTP service: proxy must skip the aitk component")
	assert.Equal(t, InstallAitk, pc.Install.Method)
	assert.Equal(t, AitkCommit, pc.Install.Version)
	assert.Equal(t, AitkDir, filepath.ToSlash(filepath.Clean(pc.Install.Target)))

	c.ResolvePaths()
	pc = c.Processes[AitkProcessKey]
	assert.Equal(t, filepath.Join("/data", filepath.FromSlash(AitkDir)), filepath.ToSlash(filepath.Clean(pc.Install.Target)))
	assert.NotContains(t, guardNames(c.ApplyPortGuard()), AitkProcessKey, "no port guard for a component that never starts")
}

func TestAitkNotSeededOnOtherPlatforms(t *testing.T) {
	setAitkPlatform(t, false)
	c := NewDefault()
	c.DataDir = "/data"
	c.ApplyAitk()
	_, ok := c.Processes[AitkProcessKey]
	assert.False(t, ok, "aitk is seeded only on windows/amd64 and linux/amd64")
}

func TestAitkManualSectionStays(t *testing.T) {
	setAitkPlatform(t, true)
	cfg := loadText(t, `port: 8080
processes:
  aitk:
    name: "My AI Toolkit"
    autostart: true
    install:
      method: aitk
      target: /opt/my-toolkit
      version: manual-pin
`)
	cfg.ApplyAitk()
	pc := cfg.Processes[AitkProcessKey]
	assert.Equal(t, "My AI Toolkit", pc.Name, "a hand-written aitk key is not duplicated or overwritten")
	assert.True(t, pc.AutoStart)
	assert.Equal(t, "manual-pin", pc.Install.Version)
	assert.Equal(t, "/opt/my-toolkit", filepath.ToSlash(filepath.Clean(pc.Install.Target)))
}

func TestAitkSeedKeepsConfigFileUntouched(t *testing.T) {
	setAitkPlatform(t, true)
	dir := t.TempDir()
	p := filepath.Join(dir, "server-config.yaml")
	text := "port: 8080\ndata_dir: " + dir + "\nactive_llm: llamacpp\n"
	require.NoError(t, os.WriteFile(p, []byte(text), 0o644))

	cfg, err := LoadWithDir(p, dir)
	require.NoError(t, err)
	_, ok := cfg.Processes[AitkProcessKey]
	assert.True(t, ok, "seeding happens in the load chain, in memory")

	got, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, text, string(got), "config file must not be rewritten by seeding")
}

func TestAitkDirsFollowPlatformSuffix(t *testing.T) {
	goos := runtime.GOOS
	assert.Equal(t, EngineDirFor("train/ai-toolkit", goos), AitkDir)
	assert.Equal(t, EngineDirFor("train/venv", goos), AitkVenvDir)
	assert.Equal(t, EngineDirFor("train/python", goos), AitkPythonDir)
	assert.Equal(t, EngineDirFor("train/wheels", goos), AitkWheelsDir)
	assert.Equal(t, EngineDirFor("train/pip-cache", goos), AitkPipCacheDir)
	assert.Equal(t, "train/ai-toolkit-windows", EngineDirFor("train/ai-toolkit", "windows"))
}

func TestAitkPins(t *testing.T) {
	assert.Equal(t, "d6a18ad72da9abca3ffb67ea8e42c25764eee61a", AitkCommit)
	assert.Len(t, DiffusersCommit, 40)
	assert.True(t, strings.HasPrefix(DiffusersCommit, "c943837899b"), DiffusersCommit)
	assert.Equal(t, "2.11.0+cu128", TorchVersion)
	assert.Equal(t, "3.12", AitkPythonVersion)
	assert.Equal(t, uint64(12)<<30, MinFreeBytes)
	assert.Equal(t, InstallMethod("aitk"), InstallAitk)
}

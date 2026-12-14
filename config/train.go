package config

import "runtime"

const (
	InstallAitk        InstallMethod = "aitk"
	AitkProcessKey                   = "aitk"
	AitkCommit                       = "d6a18ad72da9abca3ffb67ea8e42c25764eee61a"
	DiffusersCommit                  = "c943837899b16cbae2f619b8dd4f7bb6f07dd81a"
	TorchVersion                     = "2.11.0+cu128"
	TorchvisionVersion               = "0.26.0+cu128"
	TorchaudioVersion                = "2.11.0+cu128"
	AitkPythonVersion                = "3.12"
	MinFreeBytes       uint64        = 12 << 30
)

const (
	aitkToolkitDirBase  = "train/ai-toolkit"
	aitkVenvDirBase     = "train/venv"
	aitkPythonDirBase   = "train/python"
	aitkWheelsDirBase   = "train/wheels"
	aitkPipCacheDirBase = "train/pip-cache"
)

// CPythonRelease — релиз python-build-standalone с CPython 3.12.
const CPythonRelease = "20261211"

// Каталоги ai-toolkit с суффиксом платформы: папка данных может быть общим
// томом у Windows и Linux, репозиторий и venv каждой ОС держат свои.
var (
	AitkDir         = engineDir(aitkToolkitDirBase)
	AitkVenvDir     = engineDir(aitkVenvDirBase)
	AitkPythonDir   = engineDir(aitkPythonDirBase)
	AitkWheelsDir   = engineDir(aitkWheelsDirBase)
	AitkPipCacheDir = engineDir(aitkPipCacheDirBase)
)

var aitkOnThisPlatform = func() bool { return AitkSupported(runtime.GOOS, runtime.GOARCH) }

// AitkSupported — обучение LoRA ставится только на windows/amd64 и linux/amd64.
func AitkSupported(goos, goarch string) bool {
	switch goos + "/" + goarch {
	case "windows/amd64", "linux/amd64":
		return true
	}
	return false
}

func aitkProcess() ProcessConfig {
	return ProcessConfig{
		Name:      "AI Toolkit",
		AutoStart: false,
		Restart:   false,
		Install:   InstallConfig{Method: InstallAitk, Target: AitkDir, Version: AitkCommit},
	}
}

// ApplyAitk сеет компонент ai-toolkit в память: ручная секция не трогается,
// на чужих платформах компонент не создаётся, конфиг-файл не переписывается.
func (c *Config) ApplyAitk() {
	if _, ok := c.Processes[AitkProcessKey]; ok {
		return
	}
	if !aitkOnThisPlatform() {
		return
	}
	c.Processes[AitkProcessKey] = aitkProcess()
}

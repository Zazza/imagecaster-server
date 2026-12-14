package installer

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"imagecaster-server/config"
	"imagecaster-server/fsutil"
	"imagecaster-server/hide"
	"imagecaster-server/process"
)

var probeGPUKind = detectGPUKind

var ErrNoAitkPlatform = fmt.Errorf("ai-toolkit installs on windows/amd64 and linux/amd64 only")

const (
	aitkTarballURL  = "https://codeload.github.com/ostris/ai-toolkit/tar.gz/" + config.AitkCommit
	diffusersTarURL = "https://codeload.github.com/huggingface/diffusers/tar.gz/" + config.DiffusersCommit
	cpythonBaseURL  = "https://github.com/astral-sh/python-build-standalone/releases/download/" + config.CPythonRelease + "/"
	pytorchBaseURL  = "https://download.pytorch.org/whl/cu128/"
)

// SHA256 и размеры сняты с индексов при пиновке: codeload-тарболлы скачаны
// дважды и сверены побайтно, колёса — с download.pytorch.org/whl/cu128.
const (
	aitkTarballSHA  = "83b5030204f96ee66d5e77de06b768d8b677f8afca03948b1b8b70796a9f8fb4"
	aitkTarballSize = 35450521

	diffusersTarSHA  = "3f030085ae92468e67b197437fd9de3227b58b26ed0f77c97b4d7f04da09b02c"
	diffusersTarSize = 10727660

	cpythonLinuxSHA  = "cd959f38722c05b785b263c2514ef9fae32ee0f216de415986e673d6af73dda7"
	cpythonLinuxSize = 59874132
	cpythonWinSHA    = "f9dad5bbd14035202bf9598e2032ac15d3036b6ab3e1acaaa13d3f9986168b82"
	cpythonWinSize   = 47531873

	torchLinuxSHA    = "d252cf975fb18c94a85336323ad425f473df56dab35a44b00399bd70c7a3b997"
	torchLinuxSize   = 820326880
	torchWinSHA      = "7c78215c3af4f62e63f2b2e360f1722fc719b0853c7ac22666483d9810613a4c"
	torchWinSize     = 2753189216
	tvLinuxSHA       = "ccf26b4b659cfce6f2208cb8326071d51c70219a34856dfdf468d1e19af52c0d"
	tvLinuxSize      = 8057226
	tvWinSHA         = "8c0d1c4fbb2c9a4d5d41d0aaa87da20e525bcb2a154ce405725b0be59456804b"
	tvWinSize        = 9585013
	taLinuxSHA       = "78b86a17f164bdaabdcee93fdfde2587fc43b9ebf15cd61dcf730b4f8615176b"
	taLinuxSize      = 1683878
	taWinSHA         = "e0203d44b6dcf4c59f2ce38f997616e663b2a23a9e0b20ebb90ea0c787b5e86a"
	taWinSize        = 1671595
	cpythonLinuxName = "cpython-3.12.16+" + config.CPythonRelease + "-x86_64-unknown-linux-gnu-install_only.tar.gz"
	cpythonWinName   = "cpython-3.12.16+" + config.CPythonRelease + "-x86_64-pc-windows-msvc-install_only.tar.gz"
)

func aitkArtifacts(goos, goarch string, gpu GPUKind) ([]Artifact, error) {
	if goarch != "amd64" || (goos != "windows" && goos != "linux") {
		return nil, fmt.Errorf("%w: %s/%s", ErrNoAitkPlatform, goos, goarch)
	}
	if gpu != GPUNvidia {
		return nil, fmt.Errorf("ai-toolkit needs an NVIDIA GPU (detected: %s)", gpuKindLabel(gpu))
	}
	wheelTag := "manylinux_2_28_x86_64"
	cpython, cpythonSHA, cpythonSize := cpythonLinuxName, cpythonLinuxSHA, int64(cpythonLinuxSize)
	if goos == "windows" {
		wheelTag = "win_amd64"
		cpython, cpythonSHA, cpythonSize = cpythonWinName, cpythonWinSHA, int64(cpythonWinSize)
	}
	return []Artifact{
		{Name: "ai-toolkit-" + config.AitkCommit + ".tar.gz", URL: aitkTarballURL, SHA256: aitkTarballSHA, Size: aitkTarballSize, Kind: "tgz", Dest: config.EngineDirFor("train/ai-toolkit", goos), Strip: 1},
		{Name: cpython, URL: cpythonBaseURL + cpython, SHA256: cpythonSHA, Size: cpythonSize, Kind: "tgz", Dest: config.EngineDirFor("train/python", goos), Strip: 1},
		aitkTorchWheel(goos, wheelTag, "torch", config.TorchVersion, torchLinuxSHA, torchLinuxSize, torchWinSHA, torchWinSize),
		aitkTorchWheel(goos, wheelTag, "torchvision", config.TorchvisionVersion, tvLinuxSHA, tvLinuxSize, tvWinSHA, tvWinSize),
		aitkTorchWheel(goos, wheelTag, "torchaudio", config.TorchaudioVersion, taLinuxSHA, taLinuxSize, taWinSHA, taWinSize),
		{Name: "diffusers-" + config.DiffusersCommit + ".tar.gz", URL: diffusersTarURL, SHA256: diffusersTarSHA, Size: diffusersTarSize, Kind: "tgz", Dest: "train/src-" + goos + "/diffusers", Strip: 1},
	}, nil
}

func aitkTorchWheel(goos, wheelTag, pkg, version, linuxSHA string, linuxSize int64, winSHA string, winSize int64) Artifact {
	name := pkg + "-" + version + "-cp312-cp312-" + wheelTag + ".whl"
	sha, size := linuxSHA, linuxSize
	if goos == "windows" {
		sha, size = winSHA, winSize
	}
	return Artifact{Name: name, URL: pytorchBaseURL + strings.ReplaceAll(name, "+", "%2B"), SHA256: sha, Size: size, Kind: "file", Dest: config.EngineDirFor("train/wheels", goos) + "/" + name}
}

func gpuKindLabel(gpu GPUKind) string {
	switch gpu {
	case GPUNvidia:
		return "nvidia"
	case GPUVulkan:
		return "vulkan"
	}
	return "none"
}

type aitkExec func(ctx context.Context, name string, args []string, env []string) error

func (inst *Installer) aitkArtifactsFor() ([]Artifact, error) {
	if inst.AitkArtifacts != nil {
		return inst.AitkArtifacts()
	}
	return aitkArtifacts(runtime.GOOS, runtime.GOARCH, probeGPUKind())
}

func (inst *Installer) installAitk(ctx context.Context, key string, ic config.InstallConfig, lb *process.RingBuffer) error {
	if gpu := probeGPUKind(); gpu != GPUNvidia {
		return fmt.Errorf("ai-toolkit requires an NVIDIA GPU (detected: %s)", gpuKindLabel(gpu))
	}
	dataDir := inst.config.DataDir
	free := inst.FreeBytes
	if free == nil {
		free = fsutil.FreeBytes
	}
	freeBytes, err := free(dataDir)
	if err != nil {
		return fmt.Errorf("check free space in %s: %w", dataDir, err)
	}
	if freeBytes < config.MinFreeBytes {
		return fmt.Errorf("not enough free space in %s: %d GB available, ai-toolkit needs %d GB", dataDir, freeBytes>>30, config.MinFreeBytes>>30)
	}
	arts, err := inst.aitkArtifactsFor()
	if err != nil {
		return err
	}
	goos := runtime.GOOS
	target := inst.resolveTarget(ic.Target)
	if err := os.Remove(filepath.Join(target, installMark)); err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, a := range arts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := inst.fetchArtifact(ctx, key, a, inst.resolveTarget(a.Dest), ic.Version, lb); err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
	}
	exec := inst.AitkExec
	if exec == nil {
		exec = inst.runAitkCommand(lb)
	}
	pythonDir := inst.resolveTarget(config.EngineDirFor("train/python", goos))
	venvDir := inst.resolveTarget(config.EngineDirFor("train/venv", goos))
	env := aitkPipEnv(inst.resolveTarget(config.EngineDirFor("train/pip-cache", goos)))
	venvPython := venvPythonFor(venvDir, goos)
	if !fsutil.FileExists(venvPython) {
		lb.Write("Creating the virtual environment")
		if err := exec(ctx, aitkPythonFor(pythonDir, goos), []string{"-m", "venv", venvDir}, env); err != nil {
			return fmt.Errorf("create venv: %w", err)
		}
	}
	if err := inst.installAitkTorch(ctx, exec, venvDir, venvPython, goos, env, lb); err != nil {
		return err
	}
	diffusersSrc := inst.resolveTarget("train/src-" + goos + "/diffusers")
	lb.Write("Installing diffusers " + config.DiffusersCommit)
	if err := exec(ctx, venvPython, []string{"-m", "pip", "install", diffusersSrc}, env); err != nil {
		return fmt.Errorf("install diffusers: %w", err)
	}
	reqs, err := inst.aitkRequirementsFile(target, goos)
	if err != nil {
		return err
	}
	if err := exec(ctx, venvPython, []string{"-m", "pip", "install", "-r", reqs}, env); err != nil {
		return fmt.Errorf("install requirements: %w", err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(target, installMark), []byte(ic.Version+"\n"), 0o644); err != nil {
		return err
	}
	lb.Write("Installation complete")
	log.Printf("[%s] installed %s to %s", key, ic.Version, target)
	return nil
}

func aitkPipEnv(pipCacheDir string) []string {
	return []string{
		"PIP_DISABLE_PIP_VERSION_CHECK=1",
		"PIP_CACHE_DIR=" + pipCacheDir,
	}
}

func aitkPythonFor(dir, goos string) string {
	if goos == "windows" {
		return filepath.Join(dir, "python.exe")
	}
	return filepath.Join(dir, "bin", "python"+config.AitkPythonVersion)
}

func venvPythonFor(venv, goos string) string {
	if goos == "windows" {
		return filepath.Join(venv, "Scripts", "python.exe")
	}
	return filepath.Join(venv, "bin", "python")
}

// installAitkTorch ставит скачанные колёса из локального каталога (--find-links), мелкие зависимости pip стянет с PyPI;
// штамп в venv пропускает уже поставленный torch при Retry.
func (inst *Installer) installAitkTorch(ctx context.Context, exec aitkExec, venvDir, venvPython, goos string, env []string, lb *process.RingBuffer) error {
	stamp := filepath.Join(venvDir, ".torch-"+config.TorchVersion)
	if fsutil.FileExists(stamp) {
		return nil
	}
	lb.Write("Installing torch " + config.TorchVersion + " from downloaded wheels")
	wheels := inst.resolveTarget(config.EngineDirFor("train/wheels", goos))
	args := []string{
		"-m", "pip", "install", "--find-links", wheels,
		"torch==" + config.TorchVersion,
		"torchvision==" + config.TorchvisionVersion,
		"torchaudio==" + config.TorchaudioVersion,
	}
	if err := exec(ctx, venvPython, args, env); err != nil {
		return fmt.Errorf("install torch: %w", err)
	}
	if err := os.MkdirAll(venvDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(stamp, []byte(config.TorchVersion+"\n"), 0o644); err != nil {
		return err
	}
	return nil
}

// aitkRequirementsFile пишет отфильтрованную копию requirements в папку данных:
// строка git+…diffusers заменена пиннутым tarball-ом, git на машине не нужен.
func (inst *Installer) aitkRequirementsFile(toolkitDir, goos string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(toolkitDir, "requirements.txt"))
	if err != nil {
		return "", fmt.Errorf("read requirements: %w", err)
	}
	expanded, err := expandRequirementsIncludes(toolkitDir, string(raw), 0)
	if err != nil {
		return "", err
	}
	reqs := inst.resolveTarget("train/requirements-" + goos)
	if err := os.MkdirAll(filepath.Dir(reqs), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(reqs, []byte(filterDiffusersGitLine(expanded)), 0o644); err != nil {
		return "", err
	}
	return reqs, nil
}

func expandRequirementsIncludes(dir, content string, depth int) (string, error) {
	if depth > 5 {
		return "", fmt.Errorf("requirements include recursion is too deep")
	}
	var b strings.Builder
	for _, line := range strings.Split(content, "\n") {
		if name, ok := requirementsInclude(line); ok {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return "", fmt.Errorf("read requirements include %s: %w", name, err)
			}
			expanded, err := expandRequirementsIncludes(dir, string(raw), depth+1)
			if err != nil {
				return "", err
			}
			b.WriteString(expanded)
			continue
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String(), nil
}

func requirementsInclude(line string) (string, bool) {
	line = strings.TrimSpace(line)
	for _, prefix := range []string{"-r ", "-r=", "--requirement ", "--requirement="} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			rest = strings.TrimSpace(rest)
			if rest == "" || strings.ContainsAny(rest, " \t\\/") || strings.Contains(rest, "..") {
				return "", false
			}
			return rest, true
		}
	}
	return "", false
}

// filterDiffusersGitLine убирает только строку git+…huggingface/diffusers —
// её заменяет пиннутый tarball; остальные git+-зависимости остаются.
func filterDiffusersGitLine(content string) string {
	lines := strings.Split(content, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(line, "git+https://github.com/huggingface/diffusers.git") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// runAitkCommand — боевой исполнитель: вывод команды построчно в кольцевой
// буфер (логи «Подробнее ▾» в мастере установки).
func (inst *Installer) runAitkCommand(lb *process.RingBuffer) aitkExec {
	return func(ctx context.Context, name string, args []string, env []string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		hide.Window(cmd)
		cmd.Env = append(os.Environ(), env...)
		pr, pw, err := os.Pipe()
		if err != nil {
			return err
		}
		cmd.Stdout = pw
		cmd.Stderr = pw
		process.SetPlatformProcAttr(cmd)
		if err := cmd.Start(); err != nil {
			pr.Close()
			pw.Close()
			return err
		}
		pw.Close()
		go func() {
			sc := bufio.NewScanner(pr)
			sc.Buffer(make([]byte, 64*1024), 1024*1024)
			for sc.Scan() {
				if line := strings.TrimSpace(sc.Text()); line != "" {
					lb.Write(line)
				}
			}
			pr.Close()
		}()
		return cmd.Wait()
	}
}

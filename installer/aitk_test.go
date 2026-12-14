package installer

// Тесты написаны до реализации (план «инсталлятор ставит ai-toolkit», шаги 2 и 5).
// Ожидаемый от реализации контракт:
//   func aitkArtifacts(goos, goarch string, gpu GPUKind) ([]Artifact, error)
//   func filterDiffusersGitLine(content string) string
//   Installer: инъекты AitkArtifacts func() ([]Artifact, error),
//     FreeBytes func(dir string) (uint64, error),
//     AitkExec  func(ctx context.Context, name string, args []string, env []string) error
//   package var probeGPUKind = detectGPUKind — читается в NewInstaller (сеет статус
//     aitk только при Nvidia), installPlan (aitk последним при Nvidia) и installAitk
//   doInstall/checkInstalled понимают config.InstallAitk (mark-файл = releaseInstalled)

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"imagecaster-server/config"
)

func setGPU(t *testing.T, gpu GPUKind) {
	t.Helper()
	prev := probeGPUKind
	probeGPUKind = func() GPUKind { return gpu }
	t.Cleanup(func() { probeGPUKind = prev })
}

func aitkCfg(t *testing.T) *config.Config {
	t.Helper()
	if !config.AitkSupported(runtime.GOOS, runtime.GOARCH) {
		t.Skip("ai-toolkit seeds on windows/amd64 and linux/amd64 only")
	}
	cfg := config.NewDefault()
	cfg.DataDir = t.TempDir()
	cfg.ApplyAitk()
	require.Contains(t, cfg.Processes, config.AitkProcessKey, "config.ApplyAitk must seed the aitk component")
	cfg.ResolvePaths()
	return &cfg
}

func TestAitkArtifacts(t *testing.T) {
	cases := []struct {
		name   string
		goos   string
		goarch string
		gpu    GPUKind
	}{
		{"windows nvidia", "windows", "amd64", GPUNvidia},
		{"linux nvidia", "linux", "amd64", GPUNvidia},
		{"windows vulkan", "windows", "amd64", GPUVulkan},
		{"windows cpu", "windows", "amd64", GPUNone},
		{"linux vulkan", "linux", "amd64", GPUVulkan},
		{"linux cpu", "linux", "amd64", GPUNone},
		{"darwin", "darwin", "arm64", GPUNvidia},
		{"windows arm64", "windows", "arm64", GPUNvidia},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			arts, err := aitkArtifacts(tt.goos, tt.goarch, tt.gpu)
			if tt.gpu != GPUNvidia || tt.goarch != "amd64" || tt.goos == "darwin" {
				require.Error(t, err, "ai-toolkit installs only with NVIDIA on windows/amd64 and linux/amd64")
				assert.Empty(t, arts)
				return
			}
			require.NoError(t, err)
			require.Len(t, arts, 6, "toolkit tarball, CPython, three torch wheels, pinned diffusers")

			byDest := map[string][]Artifact{}
			for _, a := range arts {
				assert.Len(t, a.SHA256, 64, a.Name)
				assert.Positive(t, a.Size, a.Name)
				assert.NotEmpty(t, a.URL, a.Name)
				byDest[a.Dest] = append(byDest[a.Dest], a)
			}

			toolkit := byDest[config.EngineDirFor("train/ai-toolkit", tt.goos)]
			require.Len(t, toolkit, 1)
			assert.Equal(t, "tgz", toolkit[0].Kind)
			assert.Equal(t, 1, toolkit[0].Strip)
			assert.Contains(t, toolkit[0].URL, config.AitkCommit, "repository tarball is pinned to the commit")

			python := byDest[config.EngineDirFor("train/python", tt.goos)]
			require.Len(t, python, 1)
			assert.Equal(t, "tgz", python[0].Kind)

			var wheels []string
			for dest, group := range byDest {
				if !strings.HasPrefix(dest, config.EngineDirFor("train/wheels", tt.goos)+"/") {
					continue
				}
				for _, a := range group {
					assert.Equal(t, "file", a.Kind, a.Name)
					assert.Equal(t, 0, a.Strip, a.Name)
					assert.True(t, strings.HasSuffix(a.Name, ".whl"), a.Name)
					assert.Contains(t, a.Name, "cp312")
					assert.Contains(t, a.Name, "cu128")
					wheels = append(wheels, a.Name)
				}
			}
			joined := strings.Join(wheels, " ")
			assert.Len(t, wheels, 3)
			assert.Contains(t, joined, "torch-")
			assert.Contains(t, joined, "torchvision-")
			assert.Contains(t, joined, "torchaudio-")

			diffusers := byDest["train/src-"+tt.goos+"/diffusers"]
			require.Len(t, diffusers, 1)
			assert.Equal(t, "tgz", diffusers[0].Kind)
			assert.Equal(t, 1, diffusers[0].Strip)
			assert.Contains(t, diffusers[0].URL, config.DiffusersCommit, "diffusers tarball is pinned instead of the git+ line")
		})
	}
}

func TestAitkInInstallPlan(t *testing.T) {
	tests := []struct {
		name     string
		gpu      GPUKind
		mutate   func(c *config.Config)
		wantAitk bool
	}{
		{"nvidia: last in plan", GPUNvidia, nil, true},
		{"no nvidia: absent", GPUNone, nil, false},
		{"vulkan: absent", GPUVulkan, nil, false},
		{"component removed: absent", GPUNvidia, func(c *config.Config) { delete(c.Processes, config.AitkProcessKey) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setGPU(t, tt.gpu)
			cfg := aitkCfg(t)
			if tt.mutate != nil {
				tt.mutate(cfg)
			}
			plan := NewInstaller(cfg).installPlan()
			if !tt.wantAitk {
				assert.NotContains(t, plan, config.AitkProcessKey)
				return
			}
			assert.Equal(t, []string{config.SDCppBackendKey, config.LlamaCppProcessKey, config.AitkProcessKey}, plan, "aitk installs after sd and llm")
		})
	}
}

func TestAitkStatusNeedsNvidia(t *testing.T) {
	t.Run("no nvidia: no aitk card in the master", func(t *testing.T) {
		setGPU(t, GPUNone)
		_, ok := NewInstaller(aitkCfg(t)).Status()[config.AitkProcessKey]
		assert.False(t, ok, "the first-run master stays clean without NVIDIA")
	})
	t.Run("nvidia: seeded from the mark file", func(t *testing.T) {
		setGPU(t, GPUNvidia)
		cfg := aitkCfg(t)
		ic := cfg.Processes[config.AitkProcessKey].Install
		require.NoError(t, os.MkdirAll(ic.Target, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(ic.Target, installMark), []byte(config.AitkCommit+"\n"), 0o644))
		s, ok := NewInstaller(cfg).Status()[config.AitkProcessKey]
		require.True(t, ok)
		assert.True(t, s.Installed)
		assert.Equal(t, config.AitkCommit, s.Version)
	})
}

func TestAitkCheckInstalledByMark(t *testing.T) {
	setGPU(t, GPUNvidia)
	cfg := aitkCfg(t)
	inst := NewInstaller(cfg)
	ic := inst.getConfig(config.AitkProcessKey)
	require.NotNil(t, ic, "aitk install config comes from the seeded component")
	target := inst.resolveTarget(ic.Target)
	require.NoError(t, os.MkdirAll(target, 0o755))

	assert.False(t, inst.checkInstalled(*ic), "no mark — not installed")
	require.NoError(t, os.WriteFile(filepath.Join(target, installMark), []byte("old-commit\n"), 0o644))
	assert.False(t, inst.checkInstalled(*ic), "foreign version in the mark — not installed")
	require.NoError(t, os.WriteFile(filepath.Join(target, installMark), []byte(config.AitkCommit+"\n"), 0o644))
	assert.True(t, inst.checkInstalled(*ic))
}

func TestAitkInstallNeedsNvidiaFirst(t *testing.T) {
	setGPU(t, GPUNone)
	cfg := aitkCfg(t)
	inst := NewInstaller(cfg)
	inst.AitkArtifacts = func() ([]Artifact, error) {
		t.Error("aitk artifacts must not be fetched without NVIDIA")
		return nil, nil
	}
	err := inst.Install(config.AitkProcessKey)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NVIDIA")
	assert.False(t, inst.IsInstalled(config.AitkProcessKey))
}

func TestAitkInstallChecksFreeBytesFirst(t *testing.T) {
	setGPU(t, GPUNvidia)
	cfg := aitkCfg(t)
	inst := NewInstaller(cfg)
	var checked string
	inst.FreeBytes = func(dir string) (uint64, error) {
		checked = dir
		return 4 << 30, nil // 4 ГБ < 12 ГБ
	}
	inst.AitkArtifacts = func() ([]Artifact, error) {
		t.Error("nothing is downloaded when the disk is too small")
		return nil, nil
	}
	err := inst.Install(config.AitkProcessKey)
	require.Error(t, err)
	assert.NotEmpty(t, checked, "free space is measured before downloads")
	assert.True(t, strings.HasPrefix(checked, cfg.DataDir), "free space is measured inside the data dir: %s", checked)
	assert.False(t, inst.IsInstalled(config.AitkProcessKey))
	assert.NoFileExists(t, filepath.Join(cfg.Processes[config.AitkProcessKey].Install.Target, installMark))
}

type aitkExecCall struct {
	name string
	args []string
	env  []string
}

type aitkFile struct {
	body string
	mode int64
}

func aitkTgz(t *testing.T, files map[string]aitkFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, f := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: f.mode, Size: int64(len(f.body))}))
		_, err := tw.Write([]byte(f.body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func aitkPythonBin(goos string) string {
	if goos == "windows" {
		return "python.exe"
	}
	return "bin/python3.12"
}

func aitkWheelTag(goos string) string {
	if goos == "windows" {
		return "win_amd64"
	}
	return "manylinux_2_28_x86_64"
}

func aitkWheel(srv *rtServer, goos, name string) Artifact {
	body := []byte("wheel " + name)
	return Artifact{Name: name, URL: srv.put("/wheels/"+name, body), SHA256: rtSum(body), Size: int64(len(body)), Kind: "file", Dest: config.EngineDirFor("train/wheels", goos) + "/" + name}
}

func aitkFixtures(t *testing.T, srv *rtServer) []Artifact {
	t.Helper()
	goos := runtime.GOOS
	toolkit := aitkTgz(t, map[string]aitkFile{
		"ai-toolkit-src/run.py":           {body: "print('ai-toolkit')\n", mode: 0o644},
		"ai-toolkit-src/requirements.txt": {body: "torchao==0.10.0\ngit+https://github.com/huggingface/diffusers.git@c943837899baabbccddeeff0011223344556677\nloguru==0.7.2\n", mode: 0o644},
	})
	python := aitkTgz(t, map[string]aitkFile{
		"cpython/" + aitkPythonBin(goos): {body: "#!/bin/sh\nexit 0\n", mode: 0o755},
	})
	diffusers := aitkTgz(t, map[string]aitkFile{
		"diffusers-src/setup.py": {body: "x\n", mode: 0o644},
	})
	wheels := []Artifact{
		aitkWheel(srv, goos, "torch-2.11.0+cu128-cp312-cp312-"+aitkWheelTag(goos)+".whl"),
		aitkWheel(srv, goos, "torchvision-0.26.0+cu128-cp312-cp312-"+aitkWheelTag(goos)+".whl"),
		aitkWheel(srv, goos, "torchaudio-2.11.0+cu128-cp312-cp312-"+aitkWheelTag(goos)+".whl"),
	}
	head := []Artifact{
		{Name: "ai-toolkit.tar.gz", URL: srv.put("/ai-toolkit.tar.gz", toolkit), SHA256: rtSum(toolkit), Size: int64(len(toolkit)), Kind: "tgz", Dest: config.EngineDirFor("train/ai-toolkit", goos), Strip: 1},
		{Name: "cpython.tar.gz", URL: srv.put("/cpython.tar.gz", python), SHA256: rtSum(python), Size: int64(len(python)), Kind: "tgz", Dest: config.EngineDirFor("train/python", goos), Strip: 1},
	}
	tail := append(wheels, Artifact{Name: "diffusers.tar.gz", URL: srv.put("/diffusers.tar.gz", diffusers), SHA256: rtSum(diffusers), Size: int64(len(diffusers)), Kind: "tgz", Dest: "train/src-" + goos + "/diffusers", Strip: 1})
	return append(head, tail...)
}

func venvPythonPath(venv string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venv, "Scripts", "python.exe")
	}
	return filepath.Join(venv, "bin", "python")
}

func aitkEnvMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		}
	}
	return m
}

func aitkVenvExec(t *testing.T, calls *[]aitkExecCall) func(context.Context, string, []string, []string) error {
	t.Helper()
	return func(_ context.Context, name string, args []string, env []string) error {
		*calls = append(*calls, aitkExecCall{name: name, args: slices.Clone(args), env: slices.Clone(env)})
		if len(args) >= 2 && args[0] == "-m" && args[1] == "venv" {
			py := venvPythonPath(args[2])
			if err := os.MkdirAll(filepath.Dir(py), 0o755); err != nil {
				return err
			}
			return os.WriteFile(py, []byte("#!/bin/sh\nexit 0\n"), 0o755)
		}
		return nil
	}
}

func TestAitkInstallFlow(t *testing.T) {
	setGPU(t, GPUNvidia)
	cfg := aitkCfg(t)
	data := cfg.DataDir
	srv := newRTServer(t)

	inst := NewInstaller(cfg)
	inst.AitkArtifacts = func() ([]Artifact, error) { return aitkFixtures(t, srv), nil }
	inst.FreeBytes = func(string) (uint64, error) { return 64 << 30, nil }
	var calls []aitkExecCall
	inst.AitkExec = aitkVenvExec(t, &calls)

	require.NoError(t, inst.Install(config.AitkProcessKey))
	assert.True(t, inst.IsInstalled(config.AitkProcessKey))
	assert.Positive(t, srv.total(), "artifacts are downloaded by our downloader")

	toolkitDir := filepath.Join(data, "train", "ai-toolkit-"+runtime.GOOS)
	mark, err := os.ReadFile(filepath.Join(toolkitDir, installMark))
	require.NoError(t, err)
	assert.Equal(t, config.AitkCommit, strings.TrimSpace(string(mark)))

	vpy := venvPythonPath(filepath.Join(data, "train", "venv-"+runtime.GOOS))
	require.NotEmpty(t, calls)
	venv := calls[0]
	assert.True(t, strings.HasPrefix(venv.name, filepath.Join(data, "train", "python-"+runtime.GOOS)), "venv is built with the bundled CPython: %s", venv.name)
	assert.Equal(t, []string{"-m", "venv", filepath.Join(data, "train", "venv-"+runtime.GOOS)}, venv.args[:3])

	require.GreaterOrEqual(t, len(calls), 4, "venv, torch, diffusers, requirements: %v", calls)
	torch := calls[1]
	assert.Equal(t, vpy, torch.name)
	torchArgs := strings.Join(torch.args, " ")
	assert.NotContains(t, torchArgs, "--no-index", "small torch dependencies are pulled from PyPI, not only our wheels")
	assert.Contains(t, torchArgs, "--find-links "+filepath.Join(data, "train", "wheels-"+runtime.GOOS))
	assert.Contains(t, torchArgs, "torch=="+config.TorchVersion)
	assert.Contains(t, torchArgs, "torchvision==")
	assert.Contains(t, torchArgs, "torchaudio==")

	diffusers := calls[2]
	assert.Equal(t, vpy, diffusers.name)
	assert.Contains(t, strings.Join(diffusers.args, " "), filepath.Join(data, "train", "src-"+runtime.GOOS, "diffusers"))

	req := calls[3]
	assert.Equal(t, vpy, req.name)
	require.Contains(t, req.args, "-r")
	reqPath := req.args[slices.Index(req.args, "-r")+1]
	assert.Equal(t, filepath.Join(data, "train", "requirements-"+runtime.GOOS), reqPath)
	filtered, err := os.ReadFile(reqPath)
	require.NoError(t, err)
	assert.NotContains(t, string(filtered), "git+", "the git+ diffusers line is filtered out of the requirements copy")
	assert.Contains(t, string(filtered), "torchao==0.10.0", "other requirements are kept")

	for i, c := range calls {
		env := aitkEnvMap(c.env)
		assert.Equal(t, "1", env["PIP_DISABLE_PIP_VERSION_CHECK"], "call %d", i)
		assert.Equal(t, filepath.Join(data, "train", "pip-cache-"+runtime.GOOS), env["PIP_CACHE_DIR"], "call %d: pip cache stays inside the data dir", i)
	}

	assert.Contains(t, strings.Join(inst.Logs(config.AitkProcessKey, 20), "\n"), "Installation complete")
}

func TestAitkInstallReusesVenv(t *testing.T) {
	setGPU(t, GPUNvidia)
	cfg := aitkCfg(t)
	srv := newRTServer(t)

	run := func() []aitkExecCall {
		inst := NewInstaller(cfg)
		inst.AitkArtifacts = func() ([]Artifact, error) { return aitkFixtures(t, srv), nil }
		inst.FreeBytes = func(string) (uint64, error) { return 64 << 30, nil }
		var calls []aitkExecCall
		inst.AitkExec = aitkVenvExec(t, &calls)
		require.NoError(t, inst.Install(config.AitkProcessKey))
		return calls
	}

	require.NotEmpty(t, run(), "the first run builds the venv")

	toolkitDir := filepath.Join(cfg.DataDir, "train", "ai-toolkit-"+runtime.GOOS)
	require.NoError(t, os.Remove(filepath.Join(toolkitDir, installMark)))
	second := run()
	for _, c := range second {
		take := c.args
		if len(take) > 2 {
			take = take[:2]
		}
		assert.NotEqual(t, []string{"-m", "venv"}, take, "an existing venv is reused on retry")
	}
}

func TestFilterDiffusersGitLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"git+ diffusers line removed", "torchao==0.10.0\ngit+https://github.com/huggingface/diffusers.git@c943837899baabbccddeeff0011223344556677\nloguru==0.7.2\n", "torchao==0.10.0\nloguru==0.7.2\n"},
		{"no trailing newline", "a==1\ngit+https://github.com/huggingface/diffusers.git@c943837899baabb\n", "a==1\n"},
		{"pinned diffusers version stays", "diffusers==0.31.0\n", "diffusers==0.31.0\n"},
		{"unrelated git+ line stays", "git+https://github.com/example/other.git@abc123\n", "git+https://github.com/example/other.git@abc123\n"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, filterDiffusersGitLine(tt.in))
		})
	}
}

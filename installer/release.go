package installer

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"imagecaster-server/config"
	"imagecaster-server/dl"
	"imagecaster-server/fsutil"
	"imagecaster-server/hide"
	"imagecaster-server/process"
)

type GPUKind int

const (
	GPUNone GPUKind = iota
	GPUNvidia
	GPUVulkan
)

var ErrUnsupportedPlatform = errors.New("no stable-diffusion.cpp build for this platform")

type Artifact struct {
	Name   string
	URL    string
	SHA256 string
	SHAURL string
	Size   int64
	Kind   string
	Dest   string
	Strip  int
}

const (
	sdcppBase   = "https://github.com/leejet/stable-diffusion.cpp/releases/download/" + config.SDCppVersion + "/"
	ownBase     = "https://github.com/Zazza/imagecaster-server/releases/download/sdcpp-90cab30/"
	onnxBase    = "https://registry.npmmirror.com/-/binary/onnxruntime/v" + config.OnnxVersion + "/"
	dwposeBase  = "https://huggingface.co/yzd-v/DWPose/resolve/main/"
	onnxTarget  = "engines/onnxruntime"
	poseTarget  = "models/openpose"
	installMark = ".installed"
)

// sdcppTarget — каталог движка с суффиксом целевой платформы
// (общая папка данных у Windows и Linux).
func sdcppTarget(goos string) string {
	return config.EngineDirFor(config.SDCppDirLegacy, goos)
}

func sdcppZip(goos, name, sha string, size int64) Artifact {
	return Artifact{Name: name, URL: sdcppBase + name, SHA256: sha, Size: size, Kind: "zip", Dest: sdcppTarget(goos)}
}

func ownBuild(goos, name string) Artifact {
	return Artifact{Name: name, URL: ownBase + name, SHAURL: ownBase + name + ".sha256", Kind: "tgz", Dest: sdcppTarget(goos)}
}

func onnxArtifact(goos string) Artifact {
	a := Artifact{Kind: "tgz", Dest: onnxTarget, Strip: 1}
	switch goos {
	case "windows":
		a.Name, a.SHA256, a.Size, a.Kind = "onnxruntime-win-x64-1.31.1.zip", "5869e26bb25314375f2d5ef1877e3ea06b1543d6c710e6e4a1ec2f7177ab4b2c", 82929944, "zip"
	case "darwin":
		a.Name, a.SHA256, a.Size = "onnxruntime-osx-arm64-1.31.1.tgz", "2e1344a1926ee50eb25b38153cb6992c3567515aef0e677a1a520a1798896d6f", 36936435
	default:
		a.Name, a.SHA256, a.Size = "onnxruntime-linux-x64-1.31.1.tgz", "c849e36a1ef3e22d4ff217b9d1ce4a3cf5b9467b975610913ae959ad5b16bdc9", 11413655
	}
	a.URL = onnxBase + a.Name
	return a
}

func poseArtifacts() []Artifact {
	return []Artifact{
		{Name: "yolox_l.onnx", URL: dwposeBase + "yolox_l.onnx", SHA256: "7860ae79de6c89a3c1eb72ae9a2756c0ccfbe04b7791bb5880afabd97855a411", Size: 216746733, Kind: "file", Dest: poseTarget + "/yolox_l.onnx"},
		{Name: "dw-ll_ucoco_384.onnx", URL: dwposeBase + "dw-ll_ucoco_384.onnx", SHA256: "724f4ff2439ed61afb86fb8a1951ec39c6220682803b4a8bd4f598cd913b1843", Size: 134399116, Kind: "file", Dest: poseTarget + "/dw-ll_ucoco_384.onnx"},
	}
}

func SDCppArtifacts(goos, goarch string, gpu GPUKind) ([]Artifact, error) {
	var engine []Artifact
	switch {
	case goos == "windows" && goarch == "amd64" && gpu == GPUNvidia:
		engine = []Artifact{
			sdcppZip(goos, "sd-master-90cab30-bin-win-cuda12-x64.zip", "b5c4b936c4812232fa85e3bdffb8a18db4fa854dde184c710ecff01270e7dc55", 429602896),
			sdcppZip(goos, "cudart-sd-bin-win-cu12-x64.zip", "fe20366827d357c00797eebb58244dddab7fd9a348d70090c3871004c320f38d", 563452046),
		}
	case goos == "windows" && goarch == "amd64" && gpu == GPUVulkan:
		engine = []Artifact{sdcppZip(goos, "sd-master-90cab30-bin-win-vulkan-x64.zip", "a3591ac6771091ffa59bdf3400ae05d9bdcc49fca9ddd223e42b51066c1ef2e3", 32481854)}
	case goos == "windows" && goarch == "amd64":
		engine = []Artifact{sdcppZip(goos, "sd-master-90cab30-bin-win-cpu-x64.zip", "5969c18be19fdd6de7949ab1035f509a63b10d84137a3faa873a4623928e734f", 20446070)}
	case goos == "darwin" && goarch == "arm64":
		engine = []Artifact{sdcppZip(goos, "sd-master-90cab30-bin-Darwin-macOS-26.7.2-arm64.zip", "ed447d3eebf301bcdd32532f38d43860538a7004d801fb171dd1150d6250942f", 47924943)}
	case goos == "linux" && goarch == "amd64" && gpu == GPUNvidia:
		engine = []Artifact{ownBuild(goos, "sdcpp-linux-x86_64-cuda.tar.gz")}
	case goos == "linux" && goarch == "amd64" && gpu == GPUVulkan:
		engine = []Artifact{ownBuild(goos, "sdcpp-linux-x86_64-vulkan.tar.gz")}
	case goos == "linux" && goarch == "amd64":
		engine = []Artifact{ownBuild(goos, "sdcpp-linux-x86_64-cpu.tar.gz")}
	default:
		return nil, fmt.Errorf("%w: %s/%s", ErrUnsupportedPlatform, goos, goarch)
	}
	return append(append(engine, onnxArtifact(goos)), poseArtifacts()...), nil
}

type gpuProbe struct {
	goos   string
	run    func(name string, args ...string) ([]byte, error)
	exists func(path string) bool
	glob   func(pattern string) ([]string, error)
	getenv func(key string) string
}

func systemGPUProbe() gpuProbe {
	return gpuProbe{
		goos:   runtime.GOOS,
		run:    func(name string, args ...string) ([]byte, error) { return hide.Command(name, args...).Output() },
		exists: fsutil.FileExists,
		glob:   filepath.Glob,
		getenv: os.Getenv,
	}
}

func detectGPUKind() GPUKind {
	return systemGPUProbe().kind()
}

func (p gpuProbe) kind() GPUKind {
	bin := "nvidia-smi"
	if p.goos == "windows" {
		if found, ok := p.nvidiaSMIWindows(); ok {
			bin = found
		}
	}
	if out, err := p.run(bin, "-L"); err == nil && strings.Contains(string(out), "GPU ") {
		return GPUNvidia
	}
	if p.vulkanUsable() {
		return GPUVulkan
	}
	return GPUNone
}

func (p gpuProbe) vulkanUsable() bool {
	switch p.goos {
	case "windows":
		root := p.getenv("SystemRoot")
		return root != "" && p.exists(filepath.Join(root, "System32", "vulkan-1.dll"))
	case "linux":
		nodes, err := p.glob("/dev/dri/renderD*")
		if err != nil {
			log.Printf("[install] look for GPU render nodes: %v", err)
			return false
		}
		if len(nodes) == 0 {
			return false
		}
		for _, lib := range []string{"/usr/lib/x86_64-linux-gnu/libvulkan.so.1", "/usr/lib64/libvulkan.so.1", "/usr/lib/libvulkan.so.1"} {
			if p.exists(lib) {
				return true
			}
		}
	}
	return false
}

func (p gpuProbe) nvidiaSMIWindows() (string, bool) {
	for _, env := range []string{"ProgramW6432", "ProgramFiles"} {
		if base := p.getenv(env); base != "" {
			path := filepath.Join(base, "NVIDIA Corporation", "NVSMI", "nvidia-smi.exe")
			if p.exists(path) {
				return path, true
			}
		}
	}
	if root := p.getenv("SystemRoot"); root != "" {
		path := filepath.Join(root, "System32", "nvidia-smi.exe")
		if p.exists(path) {
			return path, true
		}
	}
	return "", false
}

func (inst *Installer) releaseArtifacts() ([]Artifact, error) {
	if inst.ReleaseArtifacts != nil {
		return inst.ReleaseArtifacts()
	}
	return SDCppArtifacts(runtime.GOOS, runtime.GOARCH, detectGPUKind())
}

func (inst *Installer) releaseInstalled(ic config.InstallConfig) bool {
	b, err := os.ReadFile(filepath.Join(inst.resolveTarget(ic.Target), installMark))
	return err == nil && strings.TrimSpace(string(b)) == ic.Version
}

func (inst *Installer) artifactDest(key string, a Artifact) string {
	if a.Kind == "file" && strings.HasPrefix(filepath.ToSlash(a.Dest), poseTarget+"/") {
		if b, ok := inst.config.Backends[key]; ok && b.PoseModelsDir != "" {
			return filepath.Join(inst.resolveTarget(b.PoseModelsDir), filepath.Base(a.Dest))
		}
	}
	return inst.resolveTarget(a.Dest)
}

func (inst *Installer) installRelease(ctx context.Context, key string, ic config.InstallConfig, lb *process.RingBuffer) error {
	arts, err := inst.artifactsFor(key)
	if err != nil {
		return err
	}
	target := inst.resolveTarget(ic.Target)
	if err := os.Remove(filepath.Join(target, installMark)); err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, a := range arts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := inst.fetchArtifact(ctx, key, a, inst.artifactDest(key, a), ic.Version, lb); err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{"sd-server", "sd-cli", "llama-server"} {
			if p := filepath.Join(target, name); fsutil.FileExists(p) {
				if err := os.Chmod(p, 0o755); err != nil {
					return err
				}
			}
		}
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

func (inst *Installer) fetchArtifact(ctx context.Context, key string, a Artifact, dest, version string, lb *process.RingBuffer) error {
	want := a.SHA256
	if want == "" && a.SHAURL != "" {
		s, err := fetchSHA(ctx, a.SHAURL)
		if err != nil {
			return fmt.Errorf("checksum: %w", err)
		}
		want = s
	}
	if len(want) != 64 {
		return fmt.Errorf("no sha256 for %s", a.Name)
	}
	if a.Kind == "file" && fsutil.FileExists(dest) && dl.VerifyFile(dest, want) == nil {
		lb.Write(a.Name + " already present")
		return nil
	}
	stamp := filepath.Join(dest, ".artifact-"+safeName(a.Name))
	if a.Kind != "file" {
		if got, err := os.ReadFile(stamp); err == nil && strings.TrimSpace(string(got)) == version+" "+strings.ToLower(want) {
			lb.Write(a.Name + " already extracted")
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+"."+safeName(a.Name)+".part")
	if err := inst.downloadResumable(ctx, key, a, part, want, lb); err != nil {
		return err
	}
	switch a.Kind {
	case "file":
		return dl.Commit(part, dest)
	case "zip", "tgz":
		defer func() {
			if err := dl.Remove(part); err != nil {
				log.Printf("[%s] remove %s: %v", key, part, err)
			}
		}()
		inst.setProgress(key, "extracting")
		if err := extractArchive(part, a.Kind, dest, a.Strip); err != nil {
			return err
		}
		return os.WriteFile(stamp, []byte(version+" "+strings.ToLower(want)+"\n"), 0o644)
	}
	return fmt.Errorf("unknown artifact kind %q", a.Kind)
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, s)
}

func (inst *Installer) downloadResumable(ctx context.Context, key string, a Artifact, part, want string, lb *process.RingBuffer) error {
	inst.setProgress(key, "downloading")
	lb.Write(fmt.Sprintf("Downloading %s", a.URL))
	return dl.Resume(ctx, a.URL, part, dl.Options{
		SHA256:     want,
		Size:       a.Size,
		OnProgress: inst.progressReporter(key, lb),
		OnStatus:   func(msg string) { lb.Write(a.Name + ": " + msg) },
	})
}

func fetchSHA(ctx context.Context, url string) (string, error) {
	resp, err := dl.Get(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return "", errors.New("empty checksum file")
	}
	return f[0], nil
}

func stripPath(name string, strip int) (string, bool) {
	name = strings.TrimPrefix(filepath.ToSlash(name), "./")
	parts := strings.Split(strings.Trim(name, "/"), "/")
	if len(parts) <= strip || parts[0] == "" {
		return "", false
	}
	return strings.Join(parts[strip:], "/"), true
}

func extractArchive(archive, kind, dest string, strip int) error {
	parent, base := filepath.Dir(dest), filepath.Base(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, "."+base+".part-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if kind == "zip" {
		err = extractZipStrip(archive, tmpDir, strip)
	} else {
		err = extractTgzStrip(archive, tmpDir, strip)
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dest); os.IsNotExist(err) {
		return fsutil.Rename(tmpDir, dest)
	}
	return mergeInto(tmpDir, dest)
}

func extractZipStrip(archive, root string, strip int) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		name, ok := stripPath(f.Name, strip)
		if !ok {
			continue
		}
		if err := writeZipEntry(root, name, f); err != nil {
			return err
		}
	}
	return nil
}

func extractTgzStrip(archive, root string, strip int) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := stripPath(hdr.Name, strip)
		if !ok {
			continue
		}
		dest, err := safeJoin(root, name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeTarFile(dest, tr, hdr.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := writeTarSymlink(root, dest, hdr.Linkname); err != nil {
				return err
			}
		}
	}
}

func writeTarSymlink(root, dest, link string) error {
	if filepath.IsAbs(link) {
		return fmt.Errorf("tar symlink escapes target: %s -> %s", dest, link)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(dest), filepath.FromSlash(link)))
	if resolved != root && !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
		return fmt.Errorf("tar symlink escapes target: %s -> %s", dest, link)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(link, dest)
}

func writeTarFile(dest string, r io.Reader, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

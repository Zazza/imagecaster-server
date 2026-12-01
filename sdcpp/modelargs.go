package sdcpp

import (
	"fmt"
	"imagecaster-server/fsutil"
	"os"
	"path/filepath"
	"strings"
)

var modelExts = []string{".safetensors", ".ckpt", ".gguf"}

func cleanName(name string) string {
	if i := strings.Index(name, " ["); i >= 0 {
		name = name[:i]
	}
	return strings.TrimSpace(name)
}

func hasModelExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, e := range modelExts {
		if ext == e {
			return true
		}
	}
	return false
}

func stem(name string) string {
	base := filepath.Base(name)
	if hasModelExt(base) {
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
	return base
}

func lookupAlias(cfg Config, name string) ([]string, bool) {
	if a, ok := cfg.Aliases[name]; ok {
		return a, true
	}
	s := stem(name)
	for k, a := range cfg.Aliases {
		if stem(k) == s {
			return a, true
		}
	}
	return nil, false
}

func within(p string, dirs ...string) bool {
	p = filepath.Clean(p)
	for _, d := range dirs {
		if d == "" {
			continue
		}
		rel, err := filepath.Rel(filepath.Clean(d), p)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

func checkpointPath(cfg Config, name string) (string, error) {
	p, err := findCheckpoint(cfg, name)
	if err != nil {
		return "", err
	}
	if !within(p, cfg.ModelsDir) {
		return "", fmt.Errorf("checkpoint %q is outside %s", name, cfg.ModelsDir)
	}
	return p, nil
}

func findCheckpoint(cfg Config, name string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	base := name
	if hasModelExt(name) {
		p := filepath.Join(cfg.ModelsDir, name)
		if fsutil.FileExists(p) {
			return p, nil
		}
		base = strings.TrimSuffix(name, filepath.Ext(name))
	}
	for _, ext := range modelExts {
		p := filepath.Join(cfg.ModelsDir, base+ext)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("checkpoint %q not found in %s", name, cfg.ModelsDir)
}

func ModelArgs(cfg Config, checkpoint string, modules []string) ([]string, error) {
	name := cleanName(checkpoint)
	if name == "" {
		return nil, fmt.Errorf("empty checkpoint")
	}
	if a, ok := lookupAlias(cfg, name); ok {
		return append([]string(nil), a...), nil
	}
	lower := strings.ToLower(stem(name))
	zimage := strings.Contains(lower, "z-image") || strings.Contains(lower, "zimage") || strings.Contains(lower, "z_image")
	if zimage && len(modules) == 0 {
		return nil, fmt.Errorf("model %q: sd.cpp cannot load an all-in-one Z-Image file; add an alias with a GGUF diffusion model, text encoder and VAE", name)
	}
	path, err := checkpointPath(cfg, name)
	if err != nil {
		return nil, err
	}
	klein := strings.Contains(lower, "klein")
	moss := strings.Contains(lower, "moss")
	if len(modules) == 0 && !klein && !moss {
		return []string{"--model", path}, nil
	}
	var vae, llm, vision, tokenizer, clipL, t5 string
	for _, m := range modules {
		mp := m
		if !filepath.IsAbs(mp) {
			if cfg.VAEDir != "" && fsutil.FileExists(filepath.Join(cfg.VAEDir, mp)) {
				mp = filepath.Join(cfg.VAEDir, mp)
			} else if cfg.TextEncoderDir != "" && fsutil.FileExists(filepath.Join(cfg.TextEncoderDir, mp)) {
				mp = filepath.Join(cfg.TextEncoderDir, mp)
			} else if cfg.TokenizerDir != "" && fsutil.FileExists(filepath.Join(cfg.TokenizerDir, mp)) {
				mp = filepath.Join(cfg.TokenizerDir, mp)
			} else if cfg.TextEncoderDir != "" {
				mp = filepath.Join(cfg.TextEncoderDir, mp)
				if !fsutil.FileExists(mp) {
					return nil, fmt.Errorf("module %q is not in the model, VAE, text encoder or tokenizer folder", m)
				}
			}
		}
		if !within(mp, cfg.VAEDir, cfg.TextEncoderDir, cfg.TokenizerDir, cfg.ModelsDir) {
			return nil, fmt.Errorf("module %q is outside the VAE, text encoder and model folders", m)
		}
		base := strings.ToLower(filepath.Base(mp))
		switch {
		case strings.EqualFold(filepath.Ext(mp), ".json"):
			tokenizer = mp
		case strings.Contains(base, "mmproj"):
			vision = mp
		case strings.Contains(base, "clip_l") || strings.Contains(base, "clip-l"):
			clipL = mp
		case strings.Contains(base, "t5xxl"):
			t5 = mp
		case isVAEModule(cfg, mp):
			vae = mp
		default:
			llm = mp
		}
	}
	if (clipL != "" || t5 != "") && llm == "" && !klein && !moss {
		if vae == "" {
			return nil, fmt.Errorf("model %q needs a VAE module next to clip_l/t5xxl, got %v", name, modules)
		}
		args := []string{"--diffusion-model", path}
		if clipL != "" {
			args = append(args, "--clip_l", clipL)
		}
		if t5 != "" {
			args = append(args, "--t5xxl", t5)
		}
		args = append(args, "--vae", vae)
		if strings.Contains(lower, "chroma") {
			args = append(args, "--model-args", "chroma_use_dit_mask=false")
		}
		return args, nil
	}
	if llm == "" && !klein && !moss {
		if vae == "" {
			return nil, fmt.Errorf("model %q: modules %v have neither a VAE nor a text encoder", name, modules)
		}
		return []string{"--model", path, "--vae", vae}, nil
	}
	if vae == "" || llm == "" {
		return nil, fmt.Errorf("model %q needs a VAE and a text encoder in modules, got %v", name, modules)
	}
	args := []string{"--diffusion-model", path, "--llm", llm, "--vae", vae}
	if tokenizer == "" && moss {
		tokenizer = filepath.Join(cfg.TokenizerDir, "moss.tokenizer.json")
	}
	if tokenizer != "" {
		args = append(args, "--tokenizer", tokenizer)
	}
	if vision != "" {
		args = append(args, "--llm_vision", vision)
	}
	return args, nil
}

func isVAEModule(cfg Config, p string) bool {
	if cfg.VAEDir != "" {
		if rel, err := filepath.Rel(cfg.VAEDir, p); err == nil && !strings.HasPrefix(rel, "..") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(filepath.Base(p)), "vae")
}

func usesSingleFile(args []string) bool {
	return len(args) > 0 && args[0] == "--model"
}

func CleanName(name string) string {
	return cleanName(name)
}

func CheckpointFiles(cfg Config, checkpoint string) []string {
	name := cleanName(checkpoint)
	if name == "" {
		return nil
	}
	if alias, ok := lookupAlias(cfg, name); ok {
		var out []string
		for _, a := range alias {
			if !strings.HasPrefix(a, "-") && fsutil.FileExists(a) {
				out = append(out, a)
			}
		}
		return out
	}
	p, err := checkpointPath(cfg, name)
	if err != nil || !fsutil.FileExists(p) {
		return nil
	}
	return []string{p}
}

func (f *Facade) CheckpointFiles(checkpoint string) []string {
	return CheckpointFiles(f.cfg, checkpoint)
}

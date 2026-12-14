package train

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"imagecaster-server/process"
)

//go:embed launcher/remap_qwen_lora.py
var remapScript []byte

const remapScriptName = "remap_qwen_lora.py"

type CommandRunner interface {
	RunCommand(ctx context.Context, name string, args ...string) error
}

type execCommandRunner struct{}

func (execCommandRunner) RunCommand(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	process.SetPlatformProcAttr(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) remapQwenLora(ctx context.Context, j *Job) {
	if j.Base != baseQwen || m.exec == nil {
		return
	}
	lora := filepath.Join(m.cfg.LoraDir, j.Name+".safetensors")
	script := filepath.Join(m.cfg.LoraDir, remapScriptName)
	if err := os.WriteFile(script, remapScript, 0o644); err != nil {
		log.Printf("[warn] %s: write qwen lora remap script: %v", j.Name, err)
		return
	}
	defer os.Remove(script)
	if err := m.exec.RunCommand(ctx, m.effectivePython(), script, lora); err != nil {
		log.Printf("[warn] %s: qwen lora remap failed, LoRA keeps ai-toolkit keys: %v", j.Name, err)
	}
}

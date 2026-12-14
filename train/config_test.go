package train

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestQwenImage2Block(t *testing.T) {
	block := qwenImage2Block("/models/qwen.safetensors")

	assert.Equal(t, `        arch: qwen_image_2
        name_or_path: "/models/qwen.safetensors"
        quantize: true
        quantize_te: true
        qtype: convrot8
        qtype_te: convrot8
        low_vram: true
`, block.model)
	assert.Equal(t, "          cache_text_embeddings: true\n", block.datasetExtra)
	assert.Equal(t, "        unload_text_encoder: true\n", block.trainExtra)
	assert.NotContains(t, block.model, "qfloat8")
	assert.Zero(t, block.resolution, "template default resolution 768 must stay")
	assert.False(t, block.ddpm, "flowmatch scheduler must stay")
}

func TestQwenImage2BlockRenders(t *testing.T) {
	dir := t.TempDir()
	spec := RunSpec{
		ConfigPath: filepath.Join(dir, "config.yaml"),
		DatasetDir: filepath.Join(dir, "dataset"),
		OutputPath: filepath.Join(dir, "output", "job", "job.safetensors"),
		Steps:      100,
	}
	require.NoError(t, writeBaseConfig(spec, "job", "job_woman", qwenImage2Block("/models/qwen.safetensors")))
	doc := readYAML(t, spec.ConfigPath)

	assert.Equal(t, "qwen_image_2", onlyValue(t, doc, "arch"))
	assert.Equal(t, "/models/qwen.safetensors", onlyValue(t, doc, "name_or_path"))
	assert.Equal(t, []any{"convrot8"}, valuesOf(doc, "qtype"))
	assert.Equal(t, []any{"convrot8"}, valuesOf(doc, "qtype_te"))
	assert.Equal(t, true, onlyValue(t, doc, "cache_text_embeddings"))
	assert.Equal(t, true, onlyValue(t, doc, "unload_text_encoder"))
	assert.Equal(t, "flowmatch", onlyValue(t, doc, "noise_scheduler"))
	res := valuesOf(doc, "resolution")
	require.NotEmpty(t, res)
	for _, r := range res {
		assert.Equal(t, []int{768}, ints(r))
	}
}

func TestTrainConfigKeepsNamesAsStrings(t *testing.T) {
	for _, name := range []string{"12", "null", "true", "false", "1_0", "anna"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			spec := RunSpec{
				ConfigPath: filepath.Join(dir, "config.yaml"),
				DatasetDir: filepath.Join(dir, "dataset"),
				OutputPath: filepath.Join(dir, "output", name, name+".safetensors"),
				Steps:      100,
			}
			require.NoError(t, writeBaseConfig(spec, name, name+"_man", sdxlBlock("/models/sdxl.safetensors")))
			data, err := os.ReadFile(spec.ConfigPath)
			require.NoError(t, err)
			var doc struct {
				Config struct {
					Name    any `yaml:"name"`
					Process []struct {
						TrainingFolder string `yaml:"training_folder"`
						TriggerWord    any    `yaml:"trigger_word"`
					} `yaml:"process"`
				} `yaml:"config"`
			}
			require.NoError(t, yaml.Unmarshal(data, &doc))
			assert.Equal(t, name, doc.Config.Name)
			require.Len(t, doc.Config.Process, 1)
			assert.Equal(t, name+"_man", doc.Config.Process[0].TriggerWord)
			assert.Equal(t, filepath.ToSlash(filepath.Join(dir, "output")), doc.Config.Process[0].TrainingFolder)
		})
	}
}

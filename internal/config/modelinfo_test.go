package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A profile's model_info is read per model, by name, quoted names included,
// and a field left out stays unset for the wiring to guess.
func TestAProfilesModelInfoLoads(t *testing.T) {
	dir := t.TempDir()
	cfg := `[providers.my-proxy]
wire = "responses"
base_url = "https://models.example.com"
models = ["gpt-5.5", "glm-5"]

[providers.my-proxy.model_info."gpt-5.5"]
reasoning = true
images = true
context_window = 400000
max_tokens = 128000

[providers.my-proxy.model_info.glm-5]
reasoning = false
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	info := loaded.Providers["my-proxy"].ModelInfo
	gpt, glm := info["gpt-5.5"], info["glm-5"]
	if gpt.Reasoning == nil || !*gpt.Reasoning || gpt.Images == nil || !*gpt.Images || gpt.ContextWindow != 400000 || gpt.MaxTokens != 128000 {
		t.Errorf("gpt-5.5 = %+v", gpt)
	}
	if glm.Reasoning == nil || *glm.Reasoning || glm.Images != nil || glm.ContextWindow != 0 {
		t.Errorf("glm-5 = %+v", glm)
	}
}

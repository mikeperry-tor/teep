package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestNearV4Config(t *testing.T) {
	for _, src := range []string{`[providers.neardirect]
near_v4_models=["a"]`, `[providers.nearcloud]
e2ee=false
near_v4_models=["a"]`, `[providers.nearcloud]
near_v4_models=[]`, `[providers.nearcloud]
near_v4_models=["a","a"]`, `[providers.nearcloud]
near_v4_models=["nearcloud:a"]`, `[providers.nearcloud]
near_v4_models=["Qwen/Qwen3-Embedding-0.6B"]`} {
		path := filepath.Join(t.TempDir(), "test.toml")
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if loadTOML(newConfig(), path) == nil || UpdateConfig(path, "nearcloud", &ObservedMeasurements{}) == nil {
			t.Fatal("accepted invalid selection")
		}
		if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, []byte(src)) {
			t.Error("modified invalid config")
		}
	}
}

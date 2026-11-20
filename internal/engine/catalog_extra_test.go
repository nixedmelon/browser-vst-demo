package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadExtraCatalogPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "extra-catalog.json")
	data := `{
		"version": "dev",
		"plugins": [{
			"key": "fb-test",
			"name": "FB Test",
			"kind": "instrument",
			"format": "vst2",
			"path": "/run/vst/fb-test.so",
			"image": "localhost/vst-demo-fullbucket:dev",
			"artifact": "fullbucket/image.tar",
			"memory": "2g",
			"startup": "2m0s"
		}]
	}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}

	plugins, err := loadExtraCatalogPaths(map[string]bool{path: true})
	if err != nil {
		t.Fatalf("load extra catalog: %v", err)
	}
	if len(plugins) != 1 {
		t.Fatalf("plugins = %+v, want one", plugins)
	}
	plugin := plugins[0]
	if plugin.Key != "fb-test" || plugin.Image != "localhost/vst-demo-fullbucket:dev" ||
		plugin.Format != "vst2" || plugin.Path != "/run/vst/fb-test.so" ||
		plugin.Startup != 2*time.Minute {
		t.Fatalf("plugin = %+v", plugin)
	}
	if plugin.Artifact != "" || plugin.Digest != "" {
		t.Fatalf("local extra catalog should not carry deployment artifacts: %+v", plugin)
	}
}

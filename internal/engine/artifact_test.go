package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestParseCatalogManifest(t *testing.T) {
	digest := "sha256:" + hex.EncodeToString(make([]byte, sha256.Size))
	manifest := `{
		"version": "catalog-1",
		"plugins": [{
			"key": "alpha",
			"name": "Alpha",
			"kind": "instrument",
			"format": "clap",
			"path": "/plugins/alpha.clap",
			"developer": "Example Audio",
			"url": "https://example.com/alpha",
			"demo": true,
			"resource": "heavy",
			"image": "localhost/alpha:dev",
			"digest": "` + digest + `",
			"artifact": "alpha/image.tar",
			"startup": "12s"
		}]
	}`
	plugins, err := ParseCatalogManifest([]byte(manifest), "/mnt/vst-plugins")
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if len(plugins) != 1 {
		t.Fatalf("plugins = %d", len(plugins))
	}
	plugin := plugins[0]
	if plugin.Key != "alpha" || plugin.Image != "localhost/alpha:dev" || plugin.Startup.String() != "12s" {
		t.Fatalf("plugin = %+v", plugin)
	}
	if plugin.Developer != "Example Audio" || plugin.URL != "https://example.com/alpha" ||
		!plugin.Demo || plugin.Resource != "heavy" {
		t.Fatalf("metadata = %+v", plugin)
	}
	if plugin.Digest != digest[len("sha256:"):] {
		t.Fatalf("digest = %q", plugin.Digest)
	}
	if plugin.Artifact != filepath.Join("/mnt/vst-plugins", "alpha", "image.tar") {
		t.Fatalf("artifact = %q", plugin.Artifact)
	}
}

func TestParseCatalogManifestRejectsBadDigest(t *testing.T) {
	manifest := `{"plugins":[{"key":"alpha","name":"Alpha","kind":"instrument","format":"clap","path":"/a","image":"a","digest":"sha256:nope"}]}`
	if _, err := ParseCatalogManifest([]byte(manifest), "."); err == nil {
		t.Fatal("bad digest was accepted")
	}
}

func TestVerifyArtifact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "image.tar")
	if err := os.WriteFile(path, []byte("artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("artifact"))
	if err := verifyArtifact(path, hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := verifyArtifact(path, hex.EncodeToString(make([]byte, sha256.Size))); err == nil {
		t.Fatal("bad digest was accepted")
	}
}

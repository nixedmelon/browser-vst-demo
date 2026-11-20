package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestEnsurePluginImageIntegration(t *testing.T) {
	if os.Getenv("VST_ARTIFACT_TEST") == "" {
		t.Skip("set VST_ARTIFACT_TEST=1 to exercise Podman artifact loading")
	}
	source := os.Getenv("VST_ARTIFACT_SOURCE")
	if source == "" {
		source = "localhost/vst-demo-host:dev"
	}
	if err := exec.Command("podman", "image", "exists", source).Run(); err != nil {
		t.Skipf("source image %s is not available", source)
	}

	const sourceTag = "localhost/vst-artifact-source:test"
	const targetTag = "localhost/vst-artifact-target:test"
	artifact := filepath.Join(t.TempDir(), "image.tar")
	cleanup := func() {
		_ = exec.Command("podman", "rmi", "-f", sourceTag, targetTag).Run()
	}
	cleanup()
	t.Cleanup(cleanup)

	if output, err := exec.Command("podman", "tag", source, sourceTag).CombinedOutput(); err != nil {
		t.Fatalf("tag source: %v: %s", err, output)
	}
	if output, err := exec.Command("podman", "save", "--format", "oci-archive", "-o", artifact, sourceTag).CombinedOutput(); err != nil {
		t.Fatalf("save artifact: %v: %s", err, output)
	}
	if output, err := exec.Command("podman", "rmi", sourceTag).CombinedOutput(); err != nil {
		t.Fatalf("remove source tag: %v: %s", err, output)
	}

	file, err := os.Open(artifact)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	plugin := Plugin{
		Key:      "artifact-test",
		Image:    targetTag,
		Artifact: artifact,
		Digest:   hex.EncodeToString(hash.Sum(nil)),
	}
	if err := EnsurePluginImage(ctx, plugin); err != nil {
		t.Fatalf("ensure image: %v", err)
	}
	if err := exec.Command("podman", "image", "exists", targetTag).Run(); err != nil {
		t.Fatalf("target image is missing: %v", err)
	}
}

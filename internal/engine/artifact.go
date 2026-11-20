package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Manifest describes plugin artifacts stored outside the worker AMI. A catalog
// can be mounted read-only from EFS and materialized into the local Podman
// store on demand.
type Manifest struct {
	Version string           `json:"version"`
	Plugins []ManifestPlugin `json:"plugins"`
}

type ManifestPlugin struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Format    string `json:"format"`
	Path      string `json:"path"`
	ID        string `json:"id,omitempty"`
	Developer string `json:"developer,omitempty"`
	URL       string `json:"url,omitempty"`
	Demo      bool   `json:"demo,omitempty"`
	Resource  string `json:"resource,omitempty"`
	Image     string `json:"image"`
	Digest    string `json:"digest,omitempty"`
	Artifact  string `json:"artifact,omitempty"`
	Runtime   string `json:"runtime,omitempty"`
	Memory    string `json:"memory,omitempty"`
	CPUs      string `json:"cpus,omitempty"`
	Pids      string `json:"pids,omitempty"`
	Startup   string `json:"startup,omitempty"`
}

// LoadCatalogManifest reads VST_CATALOG_FILE and resolves artifact paths
// relative to the manifest directory.
func LoadCatalogManifest(path string) ([]Plugin, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read catalog manifest: %w", err)
	}
	return ParseCatalogManifest(data, filepath.Dir(path))
}

// ParseCatalogManifest parses a catalog manifest and resolves relative artifact
// paths against baseDir.
func ParseCatalogManifest(data []byte, baseDir string) ([]Plugin, error) {
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parse catalog manifest: %w", err)
	}
	if len(manifest.Plugins) == 0 {
		return nil, errors.New("catalog manifest has no plugins")
	}

	plugins := make([]Plugin, 0, len(manifest.Plugins))
	seen := make(map[string]bool)
	for _, entry := range manifest.Plugins {
		if entry.Key == "" || entry.Name == "" || entry.Kind == "" || entry.Format == "" || entry.Path == "" {
			return nil, fmt.Errorf("catalog plugin %q is missing required fields", entry.Key)
		}
		if entry.Image == "" {
			return nil, fmt.Errorf("catalog plugin %q has no image", entry.Key)
		}
		if seen[entry.Key] {
			return nil, fmt.Errorf("duplicate plugin key %q in catalog manifest", entry.Key)
		}
		seen[entry.Key] = true

		startup := 30 * time.Second
		if entry.Startup != "" {
			parsed, err := time.ParseDuration(entry.Startup)
			if err != nil || parsed <= 0 {
				return nil, fmt.Errorf("catalog plugin %q has invalid startup %q", entry.Key, entry.Startup)
			}
			startup = parsed
		}

		digest, err := normalizeDigest(entry.Digest)
		if err != nil {
			return nil, fmt.Errorf("catalog plugin %q: %w", entry.Key, err)
		}

		artifact := entry.Artifact
		if artifact != "" && !filepath.IsAbs(artifact) {
			artifact = filepath.Join(baseDir, artifact)
		}

		plugins = append(plugins, Plugin{
			Key:       entry.Key,
			Name:      entry.Name,
			Kind:      entry.Kind,
			Developer: entry.Developer,
			URL:       entry.URL,
			Demo:      entry.Demo,
			Resource:  entry.Resource,
			Image:     entry.Image,
			Format:    entry.Format,
			Path:      entry.Path,
			ID:        entry.ID,
			Runtime:   entry.Runtime,
			Memory:    entry.Memory,
			CPUs:      entry.CPUs,
			Pids:      entry.Pids,
			Startup:   startup,
			Digest:    digest,
			Artifact:  artifact,
		})
	}

	sort.Slice(plugins, func(left, right int) bool {
		return plugins[left].Key < plugins[right].Key
	})
	return plugins, nil
}

func normalizeDigest(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	digest := strings.TrimPrefix(value, "sha256:")
	if len(digest) != 64 {
		return "", fmt.Errorf("invalid sha256 digest %q", value)
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", fmt.Errorf("invalid sha256 digest %q", value)
	}
	return strings.ToLower(digest), nil
}

var imageLoadMu sync.Mutex

// EnsurePluginImage materializes a manifest-backed image into the local Podman
// store. The local store is the cache; an image that already exists is reused.
func EnsurePluginImage(ctx context.Context, plugin Plugin) error {
	if plugin.Image == "" {
		return fmt.Errorf("plugin %s has no image", plugin.Key)
	}

	imageLoadMu.Lock()
	defer imageLoadMu.Unlock()

	exists, err := podmanImageExists(ctx, plugin.Image)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if plugin.Artifact == "" {
		return fmt.Errorf("image %s is not loaded and plugin %s has no artifact", plugin.Image, plugin.Key)
	}
	if err := verifyArtifact(plugin.Artifact, plugin.Digest); err != nil {
		return fmt.Errorf("plugin %s artifact: %w", plugin.Key, err)
	}

	output, err := exec.CommandContext(ctx, "podman", "load", "-i", plugin.Artifact).CombinedOutput()
	if err != nil {
		return fmt.Errorf("load plugin %s artifact: %w: %s", plugin.Key, err, strings.TrimSpace(string(output)))
	}
	exists, err = podmanImageExists(ctx, plugin.Image)
	if err != nil {
		return err
	}
	if !exists {
		// The artifact may carry a build-time tag that differs from the
		// manifest's stable tag. Point the manifest tag at the loaded image.
		if source := loadedImage(output); source != "" && source != plugin.Image {
			tagOutput, tagErr := exec.CommandContext(ctx, "podman", "tag", source, plugin.Image).CombinedOutput()
			if tagErr != nil {
				return fmt.Errorf("tag plugin %s image: %w: %s", plugin.Key, tagErr, strings.TrimSpace(string(tagOutput)))
			}
			exists, err = podmanImageExists(ctx, plugin.Image)
			if err != nil {
				return err
			}
		}
	}
	if !exists {
		return fmt.Errorf("loaded plugin %s artifact but image %s is still missing", plugin.Key, plugin.Image)
	}
	return nil
}

func loadedImage(output []byte) string {
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"Loaded image: ", "Loaded image(s): "} {
			if strings.HasPrefix(line, prefix) {
				return strings.TrimSpace(strings.TrimPrefix(line, prefix))
			}
		}
	}
	return ""
}

func podmanImageExists(ctx context.Context, image string) (bool, error) {
	err := exec.CommandContext(ctx, "podman", "image", "exists", image).Run()
	if err == nil {
		return true, nil
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) && exitError.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("check image %s: %w", image, err)
}

func verifyArtifact(path, digest string) error {
	if digest == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != digest {
		return fmt.Errorf("artifact digest mismatch: have %s, want %s", actual, digest)
	}
	return nil
}

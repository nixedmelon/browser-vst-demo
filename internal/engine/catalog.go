package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	pluginLabelKey       = "vst-demo.plugin.key"
	pluginLabelName      = "vst-demo.plugin.name"
	pluginLabelKind      = "vst-demo.plugin.kind"
	pluginLabelFormat    = "vst-demo.plugin.format"
	pluginLabelPath      = "vst-demo.plugin.path"
	pluginLabelID        = "vst-demo.plugin.id"
	pluginLabelDeveloper = "vst-demo.plugin.developer"
	pluginLabelURL       = "vst-demo.plugin.url"
	pluginLabelDemo      = "vst-demo.plugin.demo"
	pluginLabelResource  = "vst-demo.plugin.resource"
	pluginLabelRuntime   = "vst-demo.runtime"
	pluginLabelMemory    = "vst-demo.plugin.memory"
	pluginLabelCPUs      = "vst-demo.plugin.cpus"
	pluginLabelPids      = "vst-demo.plugin.pids"
	pluginLabelStartup   = "vst-demo.plugin.startup-timeout"
)

type Plugin struct {
	Key       string        `json:"key"`
	Name      string        `json:"name"`
	Kind      string        `json:"kind"`
	Developer string        `json:"developer,omitempty"`
	URL       string        `json:"url,omitempty"`
	Demo      bool          `json:"demo"`
	Resource  string        `json:"resource,omitempty"`
	Image     string        `json:"-"`
	Format    string        `json:"-"`
	Path      string        `json:"-"`
	ID        string        `json:"-"`
	Runtime   string        `json:"-"`
	Memory    string        `json:"-"`
	CPUs      string        `json:"-"`
	Pids      string        `json:"-"`
	Startup   time.Duration `json:"-"`
	Digest    string        `json:"-"`
	Artifact  string        `json:"-"`
}

func LoadCatalog(ctx context.Context, path string) ([]Plugin, error) {
	if path != "" {
		return LoadCatalogManifest(path)
	}
	return LoadLabelCatalog(ctx)
}

// LoadLabelCatalog builds a catalog from local image labels plus shared-image
// extra manifests such as images/plugins/fullbucket/extra-catalog.json.
func LoadLabelCatalog(ctx context.Context) ([]Plugin, error) {
	plugins, err := LoadLabelCatalogOnly(ctx)
	if err != nil {
		return nil, err
	}
	extra, err := loadExtraCatalogs()
	if err != nil {
		return nil, err
	}
	plugins = append(plugins, extra...)

	seen := make(map[string]bool, len(plugins))
	for _, plugin := range plugins {
		if seen[plugin.Key] {
			return nil, fmt.Errorf("duplicate plugin key %q in label and extra catalogs", plugin.Key)
		}
		seen[plugin.Key] = true
	}
	sort.Slice(plugins, func(left, right int) bool {
		return plugins[left].Key < plugins[right].Key
	})
	return plugins, nil
}

// LoadLabelCatalogOnly returns the plugins described by image labels. Catalog
// generation uses this and merges the shared-image extra manifests itself.
func LoadLabelCatalogOnly(ctx context.Context) ([]Plugin, error) {
	// Labels are part of the image list; querying them here avoids a separate
	// podman inspect process (and its startup cost) for every image.
	output, err := exec.CommandContext(ctx, "podman", "images",
		"--filter", "label="+pluginLabelKey,
		"--filter", "dangling=false",
		"--format", "{{.ID}}\t{{.Repository}}:{{.Tag}}\t{{json .Labels}}").Output()
	if err != nil {
		if exitError, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("catalog failed: %s", strings.TrimSpace(string(exitError.Stderr)))
		}
		return nil, err
	}
	return parseCatalog(string(output))
}

// loadExtraCatalogs merges catalog entries for shared images, whose one image
// cannot carry a separate label set for every plugin. Paths can be provided in
// VST_CATALOG_EXTRA, and images/plugins/*/extra-catalog.json is discovered when
// running from the repository root.
func loadExtraCatalogs() ([]Plugin, error) {
	paths := make(map[string]bool)
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if absolute, err := filepath.Abs(path); err == nil {
			path = absolute
		}
		paths[filepath.Clean(path)] = true
	}
	if value := os.Getenv("VST_CATALOG_EXTRA"); value != "" {
		for _, path := range strings.Split(value, ",") {
			add(path)
		}
	}
	matches, _ := filepath.Glob(filepath.Join("images", "plugins", "*", "extra-catalog.json"))
	for _, path := range matches {
		add(path)
	}
	return loadExtraCatalogPaths(paths)
}

func loadExtraCatalogPaths(paths map[string]bool) ([]Plugin, error) {
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)

	plugins := make([]Plugin, 0)
	for _, path := range ordered {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read extra catalog %s: %w", path, err)
		}
		parsed, err := ParseCatalogManifest(data, filepath.Dir(path))
		if err != nil {
			return nil, fmt.Errorf("extra catalog %s: %w", path, err)
		}
		for index := range parsed {
			// A label catalog uses the local Podman images; artifacts belong
			// to the generated deployment manifest.
			parsed[index].Artifact = ""
			parsed[index].Digest = ""
		}
		plugins = append(plugins, parsed...)
	}
	return plugins, nil
}

func parseCatalog(output string) ([]Plugin, error) {
	var plugins []Plugin
	seen := make(map[string]bool)
	keys := make(map[string]string)

	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		imageID := fields[0]
		if fields[1] == "<none>:<none>" {
			continue
		}
		if seen[imageID] {
			continue
		}
		seen[imageID] = true

		var labels map[string]string
		if err := json.Unmarshal([]byte(fields[2]), &labels); err != nil {
			return nil, fmt.Errorf("image %s labels: %w", imageID, err)
		}

		startup := 30 * time.Second
		if value := labels[pluginLabelStartup]; value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil || parsed <= 0 {
				return nil, fmt.Errorf("image %s has invalid %s %q", imageID, pluginLabelStartup, value)
			}
			startup = parsed
		}

		plugin := Plugin{
			Key:       labels[pluginLabelKey],
			Name:      labels[pluginLabelName],
			Kind:      labels[pluginLabelKind],
			Developer: labels[pluginLabelDeveloper],
			URL:       labels[pluginLabelURL],
			Demo:      strings.EqualFold(labels[pluginLabelDemo], "true"),
			Resource:  labels[pluginLabelResource],
			Image:     fields[1],
			Format:    labels[pluginLabelFormat],
			Path:      labels[pluginLabelPath],
			ID:        labels[pluginLabelID],
			Runtime:   labels[pluginLabelRuntime],
			Memory:    labels[pluginLabelMemory],
			CPUs:      labels[pluginLabelCPUs],
			Pids:      labels[pluginLabelPids],
			Startup:   startup,
		}
		if plugin.Key == "" || plugin.Name == "" || plugin.Kind == "" || plugin.Format == "" || plugin.Path == "" {
			return nil, fmt.Errorf("image %s is missing one of the vst-demo.plugin labels", imageID)
		}
		if previous, exists := keys[plugin.Key]; exists {
			return nil, fmt.Errorf("duplicate plugin key %q in images %s and %s", plugin.Key, previous, imageID)
		}
		keys[plugin.Key] = imageID
		plugins = append(plugins, plugin)
	}

	if len(plugins) == 0 {
		return nil, fmt.Errorf("no plugin images found (label %s); run: mise run image", pluginLabelKey)
	}

	sort.Slice(plugins, func(left, right int) bool {
		return plugins[left].Key < plugins[right].Key
	})
	return plugins, nil
}

func pluginByKey(plugins []Plugin, key string) (Plugin, bool) {
	for _, plugin := range plugins {
		if plugin.Key == key {
			return plugin, true
		}
	}
	return Plugin{}, false
}

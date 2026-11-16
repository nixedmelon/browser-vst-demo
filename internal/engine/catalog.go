package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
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

// LoadLabelCatalog builds a catalog from the labels of local Podman images.
func LoadLabelCatalog(ctx context.Context) ([]Plugin, error) {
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

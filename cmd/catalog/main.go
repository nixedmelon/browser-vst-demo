package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vst-browser-demo/internal/engine"
)

func main() {
	out := flag.String("out", "out/catalog", "artifact output directory")
	version := flag.String("version", "dev", "catalog manifest version")
	only := flag.String("only", "", "comma-separated plugin keys to publish")
	extra := flag.String("extra", "", "optional JSON manifest with additional plugin entries")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	plugins, err := engine.LoadLabelCatalogOnly(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, path := range discoverExtraCatalogs(*extra) {
		extraPlugins, err := loadExtra(path)
		if err != nil {
			log.Fatal(err)
		}
		plugins = append(plugins, extraPlugins...)
	}

	seenKeys := make(map[string]bool, len(plugins))
	for _, plugin := range plugins {
		if seenKeys[plugin.Key] {
			log.Fatalf("duplicate plugin key %q", plugin.Key)
		}
		seenKeys[plugin.Key] = true
	}

	var allowed map[string]bool
	if *only != "" {
		allowed = make(map[string]bool)
		for _, key := range strings.Split(*only, ",") {
			allowed[strings.TrimSpace(key)] = true
		}
	}

	groups := make(map[string][]engine.Plugin)
	groupOrder := make([]string, 0)
	for _, plugin := range plugins {
		if allowed != nil && !allowed[plugin.Key] {
			continue
		}
		if _, exists := groups[plugin.Image]; !exists {
			groupOrder = append(groupOrder, plugin.Image)
		}
		groups[plugin.Image] = append(groups[plugin.Image], plugin)
	}
	sort.Strings(groupOrder)

	manifest := engine.Manifest{Version: *version}
	for _, sourceImage := range groupOrder {
		group := groups[sourceImage]
		image := sourceImage
		if *version != "" {
			image = versionedImage(sourceImage, *version)
			if image != sourceImage {
				if output, err := exec.CommandContext(ctx, "podman", "tag", sourceImage, image).CombinedOutput(); err != nil {
					log.Fatalf("tag %s: %v: %s", sourceImage, err, strings.TrimSpace(string(output)))
				}
			}
		}

		artifactRel, err := groupArtifact(group)
		if err != nil {
			log.Fatal(err)
		}
		artifact := filepath.Join(*out, artifactRel)
		if err := os.MkdirAll(filepath.Dir(artifact), 0o755); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("saving %s (%s)\n", artifactRel, image)
		output, err := exec.CommandContext(ctx, "podman", "save", "--format", "oci-archive", "-o", artifact, image).CombinedOutput()
		if err != nil {
			log.Fatalf("save %s: %v: %s", image, err, strings.TrimSpace(string(output)))
		}
		if image != sourceImage {
			_ = exec.CommandContext(ctx, "podman", "rmi", image).Run()
		}

		digest, err := fileDigest(artifact)
		if err != nil {
			log.Fatal(err)
		}
		for _, plugin := range group {
			manifest.Plugins = append(manifest.Plugins, engine.ManifestPlugin{
				Key:       plugin.Key,
				Name:      plugin.Name,
				Kind:      plugin.Kind,
				Format:    plugin.Format,
				Path:      plugin.Path,
				ID:        plugin.ID,
				Developer: plugin.Developer,
				URL:       plugin.URL,
				Demo:      plugin.Demo,
				Resource:  plugin.Resource,
				Image:     image,
				Digest:    "sha256:" + digest,
				Artifact:  artifactRel,
				Runtime:   plugin.Runtime,
				Memory:    plugin.Memory,
				CPUs:      plugin.CPUs,
				Pids:      plugin.Pids,
				Startup:   plugin.Startup.String(),
			})
		}
	}

	if len(manifest.Plugins) == 0 {
		log.Fatal("no plugins selected")
	}
	sort.Slice(manifest.Plugins, func(left, right int) bool {
		return manifest.Plugins[left].Key < manifest.Plugins[right].Key
	})

	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	payload = append(payload, '\n')
	target := filepath.Join(*out, "catalog.json")
	temporary := target + ".tmp"
	if err := os.WriteFile(temporary, payload, 0o644); err != nil {
		log.Fatal(err)
	}
	if err := os.Rename(temporary, target); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %s with %d plugins\n", target, len(manifest.Plugins))
}

func discoverExtraCatalogs(explicit string) []string {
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
	if explicit != "" {
		for _, path := range strings.Split(explicit, ",") {
			add(path)
		}
	}
	matches, _ := filepath.Glob(filepath.Join("images", "plugins", "*", "extra-catalog.json"))
	for _, path := range matches {
		add(path)
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	return ordered
}

func loadExtra(path string) ([]engine.Plugin, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read extra catalog: %w", err)
	}
	var manifest engine.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parse extra catalog: %w", err)
	}
	plugins := make([]engine.Plugin, 0, len(manifest.Plugins))
	for _, entry := range manifest.Plugins {
		if entry.Key == "" || entry.Name == "" || entry.Kind == "" ||
			entry.Format == "" || entry.Path == "" || entry.Image == "" {
			return nil, fmt.Errorf("extra catalog plugin %q is missing required fields", entry.Key)
		}
		startup := 30 * time.Second
		if entry.Startup != "" {
			parsed, err := time.ParseDuration(entry.Startup)
			if err != nil || parsed <= 0 {
				return nil, fmt.Errorf("extra catalog plugin %q has invalid startup %q", entry.Key, entry.Startup)
			}
			startup = parsed
		}
		plugins = append(plugins, engine.Plugin{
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
			Artifact:  entry.Artifact,
		})
	}
	return plugins, nil
}

func versionedImage(source, version string) string {
	repository := source
	if index := strings.LastIndex(repository, ":"); index > strings.LastIndex(repository, "/") {
		repository = repository[:index]
	}
	return repository + ":" + sanitizeTag(version)
}

func groupArtifact(group []engine.Plugin) (string, error) {
	artifact := ""
	for _, plugin := range group {
		if plugin.Artifact == "" {
			continue
		}
		cleaned := filepath.Clean(plugin.Artifact)
		if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("plugin %s has an invalid artifact path %q", plugin.Key, plugin.Artifact)
		}
		if artifact != "" && artifact != cleaned {
			return "", fmt.Errorf("plugins sharing image %s have different artifacts", plugin.Image)
		}
		artifact = cleaned
	}
	if artifact != "" {
		return artifact, nil
	}
	if len(group) == 1 {
		return filepath.Join(group[0].Key, "image.tar"), nil
	}
	name := group[0].Image
	if index := strings.LastIndex(name, "/"); index >= 0 {
		name = name[index+1:]
	}
	if index := strings.LastIndex(name, ":"); index >= 0 {
		name = name[:index]
	}
	name = strings.TrimPrefix(name, "vst-demo-")
	return filepath.Join(sanitizeTag(name), "image.tar"), nil
}

func sanitizeTag(value string) string {
	var builder strings.Builder
	for _, character := range value {
		switch {
		case character >= 'a' && character <= 'z',
			character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9',
			character == '.', character == '_', character == '-':
			builder.WriteRune(character)
		default:
			builder.WriteRune('-')
		}
	}
	result := builder.String()
	if result == "" {
		return "dev"
	}
	return result
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

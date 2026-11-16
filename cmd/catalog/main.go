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
	"strings"
	"time"

	"vst-browser-demo/internal/engine"
)

func main() {
	out := flag.String("out", "out/catalog", "artifact output directory")
	version := flag.String("version", "dev", "catalog manifest version")
	only := flag.String("only", "", "comma-separated plugin keys to publish")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	plugins, err := engine.LoadLabelCatalog(ctx)
	if err != nil {
		log.Fatal(err)
	}

	var allowed map[string]bool
	if *only != "" {
		allowed = make(map[string]bool)
		for _, key := range strings.Split(*only, ",") {
			allowed[strings.TrimSpace(key)] = true
		}
	}

	manifest := engine.Manifest{Version: *version}
	for _, plugin := range plugins {
		if allowed != nil && !allowed[plugin.Key] {
			continue
		}
		dir := filepath.Join(*out, plugin.Key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatal(err)
		}
		artifact := filepath.Join(dir, "image.tar")
		image := plugin.Image
		if *version != "" {
			versioned := fmt.Sprintf("localhost/vst-demo-%s:%s", plugin.Key, sanitizeTag(*version))
			if versioned != plugin.Image {
				if output, err := exec.CommandContext(ctx, "podman", "tag", plugin.Image, versioned).CombinedOutput(); err != nil {
					log.Fatalf("tag %s: %v: %s", plugin.Key, err, strings.TrimSpace(string(output)))
				}
			}
			image = versioned
		}
		fmt.Printf("saving %s (%s)\n", plugin.Key, image)
		output, err := exec.CommandContext(ctx, "podman", "save", "--format", "oci-archive", "-o", artifact, image).CombinedOutput()
		if err != nil {
			log.Fatalf("save %s: %v: %s", plugin.Key, err, strings.TrimSpace(string(output)))
		}
		if image != plugin.Image {
			_ = exec.CommandContext(ctx, "podman", "rmi", image).Run()
		}
		digest, err := fileDigest(artifact)
		if err != nil {
			log.Fatal(err)
		}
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
			Artifact:  filepath.Join(plugin.Key, "image.tar"),
			Runtime:   plugin.Runtime,
			Memory:    plugin.Memory,
			CPUs:      plugin.CPUs,
			Pids:      plugin.Pids,
			Startup:   plugin.Startup.String(),
		})
	}
	if len(manifest.Plugins) == 0 {
		log.Fatal("no plugins selected")
	}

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

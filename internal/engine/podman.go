package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func startNodeContainer(name, session, nodeDir string, plugin Plugin) error {
	if plugin.Artifact != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := EnsurePluginImage(ctx, plugin); err != nil {
			return err
		}
	}
	memory := plugin.Memory
	if memory == "" {
		memory = "1g"
	}
	cpus := plugin.CPUs
	if cpus == "" {
		cpus = "1"
	}
	pids := plugin.Pids
	if pids == "" {
		pids = "256"
	}

	// Keep exited containers around long enough to read their logs. Podman
	// would otherwise delete a crashed container's stderr, which is where the
	// host and Wine print their crash traces.
	arguments := []string{
		"run", "-d", "--name", name,
		"--network=none",
		"--read-only",
		"--tmpfs", "/tmp:rw,size=256m",
		"--tmpfs", "/home/vst:rw,size=64m",
		"--tmpfs", "/root:rw,size=512m",
		"--tmpfs", "/run:rw,size=16m",
		"--tmpfs", "/var/lib/xkb:rw,size=16m",
		"-e", "HOME=/home/vst",
		"-e", "DISPLAY=:99",
		"-v", nodeDir + ":/run/vst:rw",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=" + pids,
		"--memory=" + memory,
		"--cpus=" + cpus,
		"--label", "vst-demo.session=" + session,
	}
	if plugin.Runtime == "wine" {
		// fuse-overlayfs inside the container overlays the baked Wine prefix
		// template onto a writable upper instead of copying it per node.
		// Mounting the fuse filesystem needs CAP_SYS_ADMIN in the container's
		// own user namespace; the capability is dropped everywhere else.
		arguments = append(arguments, "--init", "--device", "/dev/fuse", "--cap-add=CAP_SYS_ADMIN")
	}
	arguments = append(arguments,
		plugin.Image,
		"--sockets", "/run/vst",
		"--plugin", plugin.Path,
		"--format", plugin.Format,
	)
	if plugin.ID != "" {
		arguments = append(arguments, "--plugin-id", plugin.ID)
	}
	output, err := exec.Command("podman", arguments...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("podman run: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

type containerState struct {
	Status    string `json:"Status"`
	Running   bool   `json:"Running"`
	ExitCode  int    `json:"ExitCode"`
	OOMKilled bool   `json:"OOMKilled"`
	Error     string `json:"Error"`
}

func inspectContainer(name string) (containerState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "podman", "inspect", "--format", "{{json .State}}", name).CombinedOutput()
	if err != nil {
		return containerState{}, fmt.Errorf("podman inspect: %w: %s", err, strings.TrimSpace(string(output)))
	}
	var state containerState
	if err := json.Unmarshal(output, &state); err != nil {
		return containerState{}, fmt.Errorf("parse container state: %w", err)
	}
	return state, nil
}

const maxContainerLogBytes = 64 * 1024

func containerOutput(name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "podman", "logs", "--tail", "200", name).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("podman logs: %w: %s", err, strings.TrimSpace(string(output)))
	}
	if len(output) <= maxContainerLogBytes {
		return string(output), nil
	}
	return "[container output truncated]\n" + string(output[len(output)-maxContainerLogBytes:]), nil
}

func stopContainer(name string) {
	_ = exec.Command("podman", "rm", "-f", name).Run()
}

func cleanupSession(session string) {
	output, err := exec.Command("podman", "ps", "-aq", "--filter", "label=vst-demo.session="+session).Output()
	if err != nil {
		return
	}
	for _, id := range strings.Fields(string(output)) {
		_ = exec.Command("podman", "rm", "-f", id).Run()
	}
}

func cleanupOrphans() {
	output, err := exec.Command("podman", "ps", "-aq", "--filter", "label=vst-demo.session").Output()
	if err != nil {
		return
	}
	for _, id := range strings.Fields(string(output)) {
		_ = exec.Command("podman", "rm", "-f", id).Run()
	}
}

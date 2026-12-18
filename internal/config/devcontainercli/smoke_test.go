package devcontainercli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webforge/internal/config"
)

// TestSmokeUpPodman runs the real CLI against rootless Podman with a resolved,
// generated config. Skipped when the CLI (devcontainer or pnpm), podman or its socket is missing.
func TestSmokeUpPodman(t *testing.T) {
	smokeUp(t, "", 5*time.Minute)
}

// TestSmokeUpSlowEventsPodman makes `podman events` subscribe late, as it does
// when the engine is busy. The CLI waits for our container's start event, so
// Up must not lose an event that fired before the subscription was live.
func TestSmokeUpSlowEventsPodman(t *testing.T) {
	smokeUp(t, "if [ \"$1\" = events ]; then sleep 3; fi\n", time.Minute)
}

// smokeUp runs Up and Exec against Podman. hook, if set, runs in a podman
// wrapper before every podman call the CLI makes.
func smokeUp(t *testing.T, hook string, timeout time.Duration) {
	t.Helper()
	if testing.Short() {
		t.Skip("smoke test: skipped in -short")
	}
	r, err := Detect()
	if err != nil {
		t.Skip("devcontainer CLI not available: " + err.Error())
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman not on PATH")
	}
	sock := fmt.Sprintf("/run/user/%d/podman/podman.sock", os.Getuid())
	if _, err := os.Stat(sock); err != nil {
		t.Skip("podman socket not available: " + sock)
	}

	// Resolve a tiny alpine config; the repo layer names the container (admin allows runArgs).
	name := fmt.Sprintf("wftest-config-smoke-%d", time.Now().UnixNano())
	base, err := config.ParseBase([]byte(`
defaults: { image: docker.io/library/alpine:latest }
locked:
  resources: { sizes: { tiny: { cpu: 1, memory: 256Mi, disk: 1Gi } } }
  idleTimeout: 5m
  runArgs: allow
`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := config.Resolve(config.Input{
		Base: base, MachineSize: "tiny", DevcontainerPath: ".devcontainer.json",
		Devcontainer: []byte(`{
			// JSONC on purpose
			"runArgs": ["--name=` + name + `"],
			"postCreateCommand": "echo forged > /tmp/forge-smoke",
			"hostRequirements": {"cpus": 4},
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := res.WriteGenerated(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	label := "wftest-config-smoke=" + name
	t.Cleanup(func() {
		ids, _ := exec.Command(podman, "ps", "-aq", "--filter", "label="+label).Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command(podman, "rm", "-f", "-t", "0", id).Run()
		}
	})

	r.DockerPath, r.Env = podman, []string{"DOCKER_HOST=unix://" + sock}
	if hook != "" {
		r.DockerPath = filepath.Join(t.TempDir(), "podman")
		if err := os.WriteFile(r.DockerPath, []byte("#!/bin/sh\n"+hook+"exec "+podman+" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var log bytes.Buffer
	up, err := r.Up(ctx, UpOpts{WorkspaceFolder: ws, ConfigPath: cfg, IDLabels: []string{label}}, &log)
	if err != nil {
		t.Fatalf("up: %v\n%s", err, log.String())
	}
	if up.ContainerID == "" {
		t.Fatalf("no container id; log:\n%s", log.String())
	}
	t.Logf("up: %+v", up)

	// Lifecycle ran inside the container, reachable through exec.
	var out bytes.Buffer
	code, err := r.Exec(ctx, ExecOpts{WorkspaceFolder: ws, ConfigPath: cfg, IDLabels: []string{label}, Cmd: []string{"cat", "/tmp/forge-smoke"}}, &out)
	if err != nil || code != 0 || !strings.Contains(out.String(), "forged") {
		t.Errorf("exec: code %d err %v out %q", code, err, out.String())
	}

	// Locked limits reached the container, even though the repo asked for 4 CPUs.
	insp, err := exec.Command(podman, "inspect", "--format", "{{.Name}} {{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}", up.ContainerID).Output()
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if got := strings.TrimSpace(string(insp)); got != name+" 268435456 1000000000" {
		t.Errorf("inspect = %q, want %s with 256Mi memory and 1 CPU", got, name)
	}
}

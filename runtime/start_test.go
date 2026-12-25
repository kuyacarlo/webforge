// Package runtime_test exercises the POSIX scripts in runtime/bin against
// fake agent and IDE binaries. Container runs on Podman are in README.md.
package runtime_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"webforge/internal/agent"
	"webforge/internal/core"
)

// fakeBin records its args and env, then idles like a server would.
const fakeBin = `#!/bin/sh
printf '%s\n' "$@" > "$0.args"
env > "$0.env"
exec sleep 30
`

type rt struct {
	root, state string
}

// newRuntime copies the real scripts next to fake binaries in a temp dir.
func newRuntime(t *testing.T) rt {
	t.Helper()
	root := t.TempDir()
	r := rt{root: root, state: filepath.Join(root, "state")}
	for _, f := range []string{"start", "hook"} {
		b, err := os.ReadFile(filepath.Join("bin", f))
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(root, "bin", f), string(b))
	}
	write(t, filepath.Join(root, "bin", "webforge-agent"), fakeBin)
	write(t, filepath.Join(root, "openvscode-server", "bin", "openvscode-server"), fakeBin)
	t.Cleanup(func() {
		for _, p := range []string{"agent.pid", "ide.pid"} {
			if b, err := os.ReadFile(filepath.Join(r.state, p)); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
					syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	return r
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// start runs bin/start --detach with the given extra env.
func (r rt) start(t *testing.T, env ...string) string {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "start.out")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(r.root, "bin", "start"), "--detach")
	cmd.Env = append(os.Environ(), "WEBFORGE_STATE_DIR="+r.state, "WEBFORGE_USER=")
	cmd.Env = append(cmd.Env, env...)
	// Use a regular file, not a pipe: backgrounded children may keep the
	// inherited descriptors open, and CombinedOutput would wait for EOF.
	cmd.Stdout = outFile
	cmd.Stderr = outFile
	runErr := cmd.Run()
	closeErr := outFile.Close()
	out, readErr := os.ReadFile(outPath)
	if runErr != nil {
		t.Fatalf("start: %v\n%s", runErr, out)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(out)
}

// waitFile polls until path exists and returns its contents.
func waitFile(t *testing.T, path string) string {
	t.Helper()
	for i := 0; i < 100; i++ {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
	return ""
}

func (r rt) hooks(t *testing.T) []core.Hook {
	t.Helper()
	f, err := os.Open(filepath.Join(r.state, "hooks.status"))
	if err != nil {
		return nil // not written yet
	}
	defer f.Close()
	return agent.ParseHooks(f)
}

func TestStartLaunchesIDEWithConnectionTokenFile(t *testing.T) {
	r := newRuntime(t)
	r.start(t, "WEBFORGE_AGENT_TOKEN=secret", "WEBFORGE_IDE_TOKEN=tok123", "WEBFORGE_FOLDER=/workspaces/repo")

	ide := filepath.Join(r.root, "openvscode-server", "bin", "openvscode-server")
	args := strings.Fields(waitFile(t, ide+".args"))
	want := []string{"--host", "0.0.0.0", "--port", "3100", "--connection-token-file", filepath.Join(r.state, "ide-token"), "--default-folder", "/workspaces/repo"}
	joined := " " + strings.Join(args, " ") + " "
	for i := 0; i < len(want); i += 2 {
		if !strings.Contains(joined, " "+want[i]+" "+want[i+1]+" ") {
			t.Errorf("IDE args %q missing %s %s", args, want[i], want[i+1])
		}
	}
	if strings.Contains(joined, "--without-connection-token") {
		t.Errorf("IDE must never run without a connection token: %q", args)
	}

	// Token file holds the given token and is private.
	info, err := os.Stat(filepath.Join(r.state, "ide-token"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %v, want 0600", info.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(r.state, "ide-token")); string(b) != "tok123" {
		t.Errorf("token file = %q", b)
	}

	// Editor terminals inherit the IDE env, so secrets must not be in it.
	env := waitFile(t, ide+".env")
	if strings.Contains(env, "WEBFORGE_AGENT_TOKEN") || strings.Contains(env, "WEBFORGE_IDE_TOKEN") {
		t.Errorf("IDE env leaks tokens:\n%s", env)
	}
	// The agent does get its token.
	agentEnv := waitFile(t, filepath.Join(r.root, "bin", "webforge-agent.env"))
	if !strings.Contains(agentEnv, "WEBFORGE_AGENT_TOKEN=secret") {
		t.Errorf("agent env lacks its token")
	}
}

func TestStartGeneratesTokenAndIsIdempotent(t *testing.T) {
	r := newRuntime(t)
	r.start(t)
	tok, _ := os.ReadFile(filepath.Join(r.state, "ide-token"))
	if len(tok) != 32 {
		t.Fatalf("generated token %q, want 32 hex chars", tok)
	}
	pid1, _ := os.ReadFile(filepath.Join(r.state, "ide.pid"))

	out := r.start(t)
	if !strings.Contains(out, "IDE already running") || !strings.Contains(out, "agent already running") {
		t.Errorf("second start relaunched:\n%s", out)
	}
	pid2, _ := os.ReadFile(filepath.Join(r.state, "ide.pid"))
	tok2, _ := os.ReadFile(filepath.Join(r.state, "ide-token"))
	if string(pid1) != string(pid2) || string(tok) != string(tok2) {
		t.Errorf("second start changed pid or token")
	}
}

func TestPostStartHookStatusReachesAgent(t *testing.T) {
	r := newRuntime(t)
	r.start(t, "WEBFORGE_POST_START_COMMAND=true")
	waitFor(t, func() bool { h := r.hooks(t); return len(h) == 1 && h[0].Status == "ok" })
}

// A container restart keeps /tmp but runs a new PID 1: stale pid files and
// the once-per-start marker must not block the new start.
func TestRestartResetsStaleState(t *testing.T) {
	r := newRuntime(t)
	r.start(t, "WEBFORGE_POST_START_COMMAND=true")
	waitFor(t, func() bool { h := r.hooks(t); return len(h) == 1 && h[0].Status == "ok" })

	// Simulate the previous boot: its processes are gone, boot id differs.
	for _, p := range []string{"agent.pid", "ide.pid"} {
		b, _ := os.ReadFile(filepath.Join(r.state, p))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		syscall.Kill(pid, syscall.SIGKILL)
	}
	write(t, filepath.Join(r.state, "boot-id"), "previous-boot")

	out := r.start(t, "WEBFORGE_POST_START_COMMAND=false")
	if strings.Contains(out, "already running") {
		t.Errorf("restart thought old processes still run:\n%s", out)
	}
	waitFor(t, func() bool { h := r.hooks(t); return len(h) == 1 && h[0].Status == "failed" })
}

func TestHookRunRecordsFailureAndExitCode(t *testing.T) {
	r := newRuntime(t)
	cmd := exec.Command(filepath.Join(r.root, "bin", "hook"), "run", "postCreateCommand", "exit 3")
	cmd.Env = append(os.Environ(), "WEBFORGE_STATE_DIR="+r.state)
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Fatalf("hook run exit = %v, want 3", err)
	}
	b, _ := os.ReadFile(filepath.Join(r.state, "hooks.status"))
	if string(b) != "postCreateCommand running\npostCreateCommand failed\n" {
		t.Errorf("hooks.status = %q", b)
	}
	if err := exec.Command(filepath.Join(r.root, "bin", "hook"), "set", "bad name", "ok").Run(); err == nil {
		t.Errorf("hook accepted a name with a space")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition never met")
}

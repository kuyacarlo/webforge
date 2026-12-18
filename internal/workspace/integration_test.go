package workspace

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"webforge/internal/buildlog"
	"webforge/internal/core"
	"webforge/internal/engine"
)

// TestPodmanLifecycle drives Service.Create -> running -> Stop -> Start ->
// Delete against the real rootless Podman socket, cloning a public GitHub
// repo into the volume. Every engine object uses the wftest-engine- prefix.
func TestPodmanLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		sock := "/run/user/" + strconv.Itoa(os.Getuid()) + "/podman/podman.sock"
		if _, err := os.Stat(sock); err != nil {
			t.Skip("no DOCKER_HOST and no rootless Podman socket")
		}
		host = "unix://" + sock
	}
	eng, err := engine.New(engine.Options{Host: host})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := eng.Ping(ctx); err != nil {
		t.Skipf("engine unreachable: %v", err)
	}

	runtimeDir := t.TempDir()
	os.MkdirAll(filepath.Join(runtimeDir, "bin"), 0o755)
	os.WriteFile(filepath.Join(runtimeDir, "VERSION"), []byte("test-runtime"), 0o644)

	store := newFakeStore()
	logs := buildlog.New(t.TempDir(), 1000)
	resolver := &fakeResolver{maxPer: 2, onCreate: "echo created > /workspaces/.oncreate", image: "docker.io/library/alpine:latest"}
	runner := &fakeRunner{engine: eng, image: "docker.io/library/alpine:latest"}
	svc := New(Config{
		Store: store, Engine: eng, Log: logs,
		Hosts:    func(context.Context, int64) (core.GitHost, error) { return &fakeHost{}, nil },
		Resolver: resolver, Runner: runner,
		RuntimeDir: runtimeDir, Prefix: "wftest-engine-",
	})
	r := core.CreateRequest{ProviderID: 1, RepoFullName: "octocat/Hello-World", Branch: "master", MachineSize: "small"}

	ws, err := svc.Create(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	name := "wftest-engine-" + ws.Name
	t.Cleanup(func() {
		// Belt and braces: remove only this test's objects.
		c := context.Background()
		_ = eng.Remove(c, name+"-clone")
		_ = eng.Remove(c, name)
		_ = eng.RemoveVolume(c, name)
		_ = eng.RemoveNetwork(c, name)
	})
	svc.Wait()

	got, _ := store.Workspace(ctx, ws.ID)
	if got.State != core.StateRunning {
		var lines []string
		ch, stop := logs.Subscribe(ws.ID)
		for ev := range ch {
			lines = append(lines, ev.Kind+" "+ev.Step+ev.Line+ev.Err)
		}
		stop()
		t.Fatalf("state = %s\n%s", got.State, strings.Join(lines, "\n"))
	}
	if len(got.CommitSHA) != 40 {
		t.Errorf("commit sha = %q", got.CommitSHA)
	}
	b, _ := store.LatestBuild(ctx, ws.ID)
	if data, err := os.ReadFile(b.LogRef); err != nil || !strings.Contains(string(data), "==> ready") {
		t.Errorf("log file %s: %v", b.LogRef, err)
	}

	sh := func(cid, script string) string {
		t.Helper()
		var out bytes.Buffer
		code, err := eng.Exec(ctx, cid, []string{"sh", "-c", script}, &out)
		if err != nil || code != 0 {
			t.Fatalf("exec %q: code %d err %v out %s", script, code, err, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	if out := sh(got.ContainerID, "cat /workspaces/Hello-World/README /workspaces/.oncreate /opt/webforge/VERSION"); !strings.Contains(out, "Hello World") || !strings.Contains(out, "created") || !strings.Contains(out, "test-runtime") {
		t.Errorf("container view = %q", out)
	}
	if out := sh(got.ContainerID, "grep -rl tok-SECRET /workspaces || echo clean"); out != "clean" {
		t.Errorf("token on the volume: %s", out)
	}
	sh(got.ContainerID, "echo work > /workspaces/Hello-World/wip.txt")
	if podman(t, "container", "exists", name+"-clone") {
		t.Error("clone container left behind")
	}

	// Stop removes the container, keeps the volume.
	if err := svc.Stop(ctx, owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	if podman(t, "container", "exists", name) || !podman(t, "volume", "exists", name) {
		t.Error("stop: container should be gone and the volume kept")
	}

	// Start reuses the volume without a build.
	if err := svc.Start(ctx, owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = store.Workspace(ctx, ws.ID)
	if got.State != core.StateRunning || runner.buildCount() != 1 {
		t.Fatalf("after start: state %s builds %d", got.State, runner.buildCount())
	}
	if out := sh(got.ContainerID, "cat /workspaces/Hello-World/wip.txt"); out != "work" {
		t.Errorf("work lost across stop/start: %q", out)
	}

	// Delete removes container, volume and network.
	if err := svc.Delete(ctx, owner, ws.ID); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"container", "volume", "network"} {
		if podman(t, kind, "exists", name) {
			t.Errorf("%s %s still exists after delete", kind, name)
		}
	}
}

// podman runs a podman CLI check and reports success.
func podman(t *testing.T, args ...string) bool {
	t.Helper()
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman CLI not found")
	}
	return exec.Command("podman", args...).Run() == nil
}

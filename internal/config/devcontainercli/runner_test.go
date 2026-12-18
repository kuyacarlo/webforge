package devcontainercli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestUpArgs(t *testing.T) {
	r := Runner{Command: []string{"devcontainer"}, DockerPath: "podman"}
	got, err := r.upArgs(UpOpts{
		WorkspaceFolder: "/ws/demo", ConfigPath: "/tmp/gen/devcontainer.json",
		IDLabels: []string{"webforge.workspace=12"}, RemoveExisting: true,
		SecretsFile: "/tmp/gen/secrets.json", DotfilesRepo: "https://example.com/d", DotfilesInstall: "./install.sh",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "devcontainer up --workspace-folder /ws/demo --config /tmp/gen/devcontainer.json --docker-path podman --log-format text " +
		"--id-label webforge.workspace=12 --remove-existing-container --secrets-file /tmp/gen/secrets.json " +
		"--dotfiles-repository https://example.com/d --dotfiles-install-command ./install.sh"
	if strings.Join(got, " ") != want {
		t.Errorf("args =\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
}

func TestArgsRequireGeneratedConfig(t *testing.T) {
	r := Runner{Command: []string{"devcontainer"}, DockerPath: "podman"}
	if _, err := r.upArgs(UpOpts{WorkspaceFolder: "/ws"}); err == nil || !strings.Contains(err.Error(), "config") {
		t.Errorf("up without --config must fail (never read the raw repo file), got %v", err)
	}
	if _, err := r.upArgs(UpOpts{ConfigPath: "/c.json"}); err == nil {
		t.Error("up without workspace folder must fail")
	}
	if _, err := r.buildArgs(BuildOpts{WorkspaceFolder: "/ws"}); err == nil {
		t.Error("build without --config must fail")
	}
	if _, err := r.execArgs(ExecOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json"}); err == nil {
		t.Error("exec without a command must fail")
	}
}

func TestOtherArgs(t *testing.T) {
	r := Runner{Command: []string{"pnpm", "dlx", "@devcontainers/cli"}, DockerPath: "docker"}
	cases := []struct {
		name string
		got  func() ([]string, error)
		want string
	}{
		{"build", func() ([]string, error) {
			return r.buildArgs(BuildOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json", ImageName: "wf/demo:1"})
		}, "pnpm dlx @devcontainers/cli build --workspace-folder /ws --config /c.json --docker-path docker --log-format text --image-name wf/demo:1"},
		{"read-configuration", func() ([]string, error) {
			return r.readArgs(ReadOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json", IDLabels: []string{"a=b"}, IncludeMerged: true})
		}, "pnpm dlx @devcontainers/cli read-configuration --workspace-folder /ws --config /c.json --docker-path docker --log-format text --id-label a=b --include-merged-configuration"},
		{"exec", func() ([]string, error) {
			return r.execArgs(ExecOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json", IDLabels: []string{"a=b"}, RemoteEnv: []string{"X=1"}, Cmd: []string{"ls", "-la"}})
		}, "pnpm dlx @devcontainers/cli exec --workspace-folder /ws --config /c.json --docker-path docker --log-format text --id-label a=b --remote-env X=1 ls -la"},
	}
	for _, c := range cases {
		got, err := c.got()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s args =\n%s\nwant\n%s", c.name, strings.Join(got, " "), c.want)
		}
	}
}

func TestParseOutcome(t *testing.T) {
	cases := []struct {
		name    string
		lines   []string
		wantID  string
		wantErr string
	}{
		{"success last line", []string{"log", `{"outcome":"success","containerId":"abc","remoteUser":"node","remoteWorkspaceFolder":"/workspaces/demo"}`}, "abc", ""},
		{"trailing blank", []string{`{"outcome":"success","containerId":"abc"}`, ""}, "abc", ""},
		{"error outcome", []string{`{"outcome":"error","message":"boom","description":"image pull failed"}`}, "", "boom: image pull failed"},
		{"no outcome", []string{"just logs", `{"not":"it"}`}, "", "no result"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o, err := parseOutcome(c.lines)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Errorf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil || o.ContainerID != c.wantID {
				t.Errorf("outcome = %+v, %v", o, err)
			}
		})
	}
}

// fakeCLI writes a shell script that records argv and env, logs to stderr and
// prints a result line on stdout, like @devcontainers/cli does.
func fakeCLI(t *testing.T, stdout string, exit int) (Runner, string) {
	t.Helper()
	dir := t.TempDir()
	rec := filepath.Join(dir, "record")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > " + rec + ".args\n" +
		"env > " + rec + ".env\n" +
		"echo 'step one' >&2\n" +
		"echo 'step two'\n" +
		"printf '%s\\n' '" + stdout + "'\n" +
		"exit " + string(rune('0'+exit)) + "\n"
	bin := filepath.Join(dir, "devcontainer")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return Runner{Command: []string{bin}, DockerPath: "podman", Env: []string{"DOCKER_HOST=unix:///run/test.sock"}}, rec
}

func TestUpStreamsAndParses(t *testing.T) {
	t.Setenv("WEBFORGE_DB_URL", "postgres://secret")
	r, rec := fakeCLI(t, `{"outcome":"success","containerId":"c0ffee","remoteUser":"node","remoteWorkspaceFolder":"/workspaces/demo"}`, 0)
	var out bytes.Buffer
	res, err := r.Up(context.Background(), UpOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json", IDLabels: []string{"x=1"}}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if res != (UpResult{ContainerID: "c0ffee", RemoteUser: "node", RemoteWorkspaceFolder: "/workspaces/demo"}) {
		t.Errorf("result = %+v", res)
	}
	for _, want := range []string{"step one\n", "step two\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing %q", out.String(), want)
		}
	}
	if strings.Contains(out.String(), "outcome") {
		t.Errorf("result JSON should not be echoed to the build log: %q", out.String())
	}
	args, _ := os.ReadFile(rec + ".args")
	if !strings.Contains(string(args), "--config\n/c.json\n") || !regexp.MustCompile(`--docker-path\n/\S+/podman\n`).Match(args) {
		t.Errorf("argv = %q", args)
	}
	// The CLI substitutes ${localEnv:...}, so it must not see the control plane's env.
	env, _ := os.ReadFile(rec + ".env")
	if strings.Contains(string(env), "WEBFORGE_DB_URL") {
		t.Error("control-plane env leaked to the CLI process")
	}
	if !strings.Contains(string(env), "DOCKER_HOST=unix:///run/test.sock") || !strings.Contains(string(env), "PATH=") {
		t.Errorf("CLI env missing DOCKER_HOST or PATH: %s", env)
	}
}

// The docker-path wrapper Up hands the CLI replays events from before the
// run, so a start event that fires before the stream is live is not lost.
func TestEventsSinceShim(t *testing.T) {
	dir := t.TempDir()
	engine := filepath.Join(dir, "it's podman")
	if err := os.WriteFile(engine, []byte("#!/bin/sh\necho \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := Runner{DockerPath: engine}.eventsSinceShim(time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		"events --format json --filter event=start": "events --since 1700000000 --format json --filter event=start",
		"ps -q -a --filter label=x=1":               "ps -q -a --filter label=x=1",
		"-v":                                        "-v",
	} {
		out, err := exec.Command(path, strings.Fields(args)...).Output()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s -> %q (%v), want %q", args, out, err, want)
		}
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s", path)
	}
}

func TestUpErrorOutcome(t *testing.T) {
	r, _ := fakeCLI(t, `{"outcome":"error","message":"Command failed","description":"postCreateCommand exited 1"}`, 1)
	_, err := r.Up(context.Background(), UpOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "postCreateCommand exited 1") {
		t.Errorf("err = %v", err)
	}
}

func TestExecExitCode(t *testing.T) {
	r, _ := fakeCLI(t, "hello from container", 3)
	var out bytes.Buffer
	code, err := r.Exec(context.Background(), ExecOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json", Cmd: []string{"false"}}, &out)
	if err != nil || code != 3 {
		t.Errorf("code = %d, err = %v", code, err)
	}
	if !strings.Contains(out.String(), "hello from container") {
		t.Errorf("exec output = %q", out.String())
	}
}

func TestReadConfiguration(t *testing.T) {
	r, _ := fakeCLI(t, `{"configuration":{"image":"alpine"}}`, 0)
	raw, err := r.ReadConfiguration(context.Background(), ReadOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json"}, &bytes.Buffer{})
	if err != nil || !strings.Contains(string(raw), `"image":"alpine"`) {
		t.Errorf("raw = %s, err = %v", raw, err)
	}
}

func TestCancelStopsCLI(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "devcontainer")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\necho started\nexec sleep 30\n"), 0o755)
	r := Runner{Command: []string{bin}, DockerPath: "podman"}
	ctx, cancel := context.WithCancel(context.Background())
	out := &notifyWriter{ch: make(chan struct{}, 1)}
	errc := make(chan error, 1)
	go func() {
		_, err := r.Up(ctx, UpOpts{WorkspaceFolder: "/ws", ConfigPath: "/c.json"}, out)
		errc <- err
	}()
	<-out.ch
	cancel()
	if err := <-errc; err == nil {
		t.Error("canceled up must return an error")
	}
}

type notifyWriter struct{ ch chan struct{} }

func (w *notifyWriter) Write(p []byte) (int, error) {
	select {
	case w.ch <- struct{}{}:
	default:
	}
	return len(p), nil
}

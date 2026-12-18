// Package devcontainercli shells out to the upstream @devcontainers/cli.
// WebForge never forks the CLI; it hands it a generated devcontainer.json
// (see config.Result.GeneratedDevcontainer) and streams its output.
package devcontainercli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Runner runs one CLI binary against one container engine.
type Runner struct {
	Command    []string // e.g. {"devcontainer"} or {"pnpm", "dlx", "@devcontainers/cli"}
	DockerPath string   // "podman" or "docker"
	Env        []string // extra KEY=VALUE for the CLI process, e.g. DOCKER_HOST
}

// Detect prefers a devcontainer binary on PATH, then pnpm dlx, and podman over docker.
func Detect() (Runner, error) {
	var r Runner
	if p, err := exec.LookPath("devcontainer"); err == nil {
		r.Command = []string{p}
	} else if p, err := exec.LookPath("pnpm"); err == nil {
		r.Command = []string{p, "dlx", "@devcontainers/cli"}
	} else {
		return r, errors.New("devcontainer CLI not found: install @devcontainers/cli or pnpm")
	}
	for _, engine := range []string{"podman", "docker"} {
		if p, err := exec.LookPath(engine); err == nil {
			r.DockerPath = p
			return r, nil
		}
	}
	return r, errors.New("no container engine CLI found: install podman or docker")
}

// UpOpts are the flags for `devcontainer up`. ConfigPath must be the generated file.
type UpOpts struct {
	WorkspaceFolder string
	ConfigPath      string
	IDLabels        []string // name=value, used to find the container again
	RemoveExisting  bool
	SecretsFile     string
	DotfilesRepo    string
	DotfilesInstall string
	DotfilesTarget  string
}

// UpResult is the CLI's final JSON line on success.
type UpResult struct {
	ContainerID           string `json:"containerId"`
	RemoteUser            string `json:"remoteUser"`
	RemoteWorkspaceFolder string `json:"remoteWorkspaceFolder"`
}

type BuildOpts struct {
	WorkspaceFolder string
	ConfigPath      string
	ImageName       string
}

type ReadOpts struct {
	WorkspaceFolder string
	ConfigPath      string
	IDLabels        []string
	IncludeMerged   bool
}

type ExecOpts struct {
	WorkspaceFolder string
	ConfigPath      string
	IDLabels        []string
	RemoteEnv       []string // name=value
	Cmd             []string
}

// common builds the flags every subcommand shares and enforces the generated config.
func (r Runner) common(sub, folder, config string, labels []string) ([]string, error) {
	if folder == "" {
		return nil, fmt.Errorf("devcontainer %s: workspace folder is required", sub)
	}
	if config == "" {
		return nil, fmt.Errorf("devcontainer %s: --config (the generated devcontainer.json) is required", sub)
	}
	args := append(append([]string{}, r.Command...), sub, "--workspace-folder", folder, "--config", config)
	if r.DockerPath != "" {
		args = append(args, "--docker-path", r.DockerPath)
	}
	args = append(args, "--log-format", "text")
	for _, l := range labels {
		args = append(args, "--id-label", l)
	}
	return args, nil
}

func addFlag(args []string, name, value string) []string {
	if value == "" {
		return args
	}
	return append(args, name, value)
}

func (r Runner) upArgs(o UpOpts) ([]string, error) {
	args, err := r.common("up", o.WorkspaceFolder, o.ConfigPath, o.IDLabels)
	if err != nil {
		return nil, err
	}
	if o.RemoveExisting {
		args = append(args, "--remove-existing-container")
	}
	args = addFlag(args, "--secrets-file", o.SecretsFile)
	args = addFlag(args, "--dotfiles-repository", o.DotfilesRepo)
	args = addFlag(args, "--dotfiles-install-command", o.DotfilesInstall)
	return addFlag(args, "--dotfiles-target-path", o.DotfilesTarget), nil
}

func (r Runner) buildArgs(o BuildOpts) ([]string, error) {
	args, err := r.common("build", o.WorkspaceFolder, o.ConfigPath, nil)
	if err != nil {
		return nil, err
	}
	return addFlag(args, "--image-name", o.ImageName), nil
}

func (r Runner) readArgs(o ReadOpts) ([]string, error) {
	args, err := r.common("read-configuration", o.WorkspaceFolder, o.ConfigPath, o.IDLabels)
	if err != nil {
		return nil, err
	}
	if o.IncludeMerged {
		args = append(args, "--include-merged-configuration")
	}
	return args, nil
}

func (r Runner) execArgs(o ExecOpts) ([]string, error) {
	if len(o.Cmd) == 0 {
		return nil, errors.New("devcontainer exec: a command is required")
	}
	args, err := r.common("exec", o.WorkspaceFolder, o.ConfigPath, o.IDLabels)
	if err != nil {
		return nil, err
	}
	for _, e := range o.RemoteEnv {
		args = append(args, "--remote-env", e)
	}
	return append(args, o.Cmd...), nil
}

// Up creates or reuses the dev container, streaming CLI output to out line by line.
func (r Runner) Up(ctx context.Context, o UpOpts, out io.Writer) (UpResult, error) {
	dockerPath, cleanup, err := r.eventsSinceShim(time.Now().Add(-time.Second))
	if err != nil {
		return UpResult{}, fmt.Errorf("devcontainer up: %w", err)
	}
	defer cleanup()
	r.DockerPath = dockerPath
	args, err := r.upArgs(o)
	if err != nil {
		return UpResult{}, err
	}
	stdout, runErr := r.run(ctx, args, out, true)
	res, err := parseOutcome(stdout)
	switch {
	case ctx.Err() != nil:
		return UpResult{}, fmt.Errorf("devcontainer up: %w", ctx.Err())
	case err != nil && runErr != nil && errors.Is(err, errNoResult):
		return UpResult{}, fmt.Errorf("devcontainer up: %w", runErr)
	case err != nil:
		return UpResult{}, fmt.Errorf("devcontainer up: %w", err)
	case runErr != nil:
		return UpResult{}, fmt.Errorf("devcontainer up: %w", runErr)
	}
	return res, nil
}

// eventsSinceShim returns a docker-path wrapper that adds --since to `events`.
// `devcontainer up` runs the container, then waits for its start event on an
// `events` stream it opened just before, with no --since. When the engine is
// busy that stream goes live after the container started, the event is lost
// and the CLI waits forever. Replaying from since closes that window.
func (r Runner) eventsSinceShim(since time.Time) (string, func(), error) {
	engine := r.DockerPath
	if engine == "" {
		engine = "docker"
	}
	dir, err := os.MkdirTemp("", "webforge-docker-path-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = events ]; then shift; set -- events --since " + strconv.FormatInt(since.Unix(), 10) + " \"$@\"; fi\n" +
		"exec " + shellQuote(engine) + " \"$@\"\n"
	// Keeps the engine name so CLI logs stay readable; `-v` passes through for engine detection.
	path := filepath.Join(dir, filepath.Base(engine))
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Build builds the image only, without starting a container.
func (r Runner) Build(ctx context.Context, o BuildOpts, out io.Writer) error {
	args, err := r.buildArgs(o)
	if err != nil {
		return err
	}
	stdout, runErr := r.run(ctx, args, out, true)
	if _, err := parseOutcome(stdout); err != nil && !errors.Is(err, errNoResult) {
		return fmt.Errorf("devcontainer build: %w", err)
	}
	if runErr != nil {
		return fmt.Errorf("devcontainer build: %w", runErr)
	}
	return nil
}

// ReadConfiguration returns the CLI's JSON view of the config.
func (r Runner) ReadConfiguration(ctx context.Context, o ReadOpts, out io.Writer) (json.RawMessage, error) {
	args, err := r.readArgs(o)
	if err != nil {
		return nil, err
	}
	stdout, runErr := r.run(ctx, args, out, false)
	if runErr != nil {
		return nil, fmt.Errorf("devcontainer read-configuration: %w", runErr)
	}
	for i := len(stdout) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(stdout[i]); strings.HasPrefix(line, "{") && json.Valid([]byte(line)) {
			return json.RawMessage(line), nil
		}
	}
	return nil, errors.New("devcontainer read-configuration: no JSON in output")
}

// Exec runs a command in the dev container and returns its exit code.
func (r Runner) Exec(ctx context.Context, o ExecOpts, out io.Writer) (int, error) {
	args, err := r.execArgs(o)
	if err != nil {
		return -1, err
	}
	_, runErr := r.run(ctx, args, out, false)
	var ee *exec.ExitError
	if errors.As(runErr, &ee) && ctx.Err() == nil {
		return ee.ExitCode(), nil
	}
	if runErr != nil {
		return -1, fmt.Errorf("devcontainer exec: %w", runErr)
	}
	return 0, nil
}

// passEnv is all the CLI gets from our environment. The CLI expands
// ${localEnv:...}, so the control plane's secrets must never be visible to it.
var passEnv = []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR", "XDG_RUNTIME_DIR",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "DOCKER_HOST", "CONTAINER_HOST", "DOCKER_CONFIG", "REGISTRY_AUTH_FILE", "PNPM_HOME"}

func (r Runner) env() []string {
	var env []string
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, r.Env...)
}

// run starts the CLI, copies stdout and stderr lines to out as they arrive,
// and returns stdout lines. hideResult keeps the final JSON result line out of out.
func (r Runner) run(ctx context.Context, args []string, out io.Writer, hideResult bool) ([]string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = r.env()
	// Own process group so cancel also stops the CLI's podman/docker children.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	var mu sync.Mutex
	var stdout []string
	var wg sync.WaitGroup
	pump := func(rd io.Reader, isStdout bool) {
		defer wg.Done()
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			if isStdout {
				stdout = append(stdout, line)
			}
			if !(hideResult && isStdout && isOutcome(line)) {
				fmt.Fprintln(out, line)
			}
			mu.Unlock()
		}
	}
	wg.Add(2)
	go pump(stdoutPipe, true)
	go pump(stderrPipe, false)
	wg.Wait()
	return stdout, cmd.Wait()
}

var errNoResult = errors.New("no result line from the CLI")

type outcome struct {
	Outcome     string `json:"outcome"`
	Message     string `json:"message"`
	Description string `json:"description"`
	UpResult
}

func isOutcome(line string) bool {
	var o outcome
	return strings.HasPrefix(strings.TrimSpace(line), "{") && json.Unmarshal([]byte(line), &o) == nil && o.Outcome != ""
}

// parseOutcome reads the last {"outcome": ...} line the CLI prints on stdout.
func parseOutcome(lines []string) (UpResult, error) {
	for i := len(lines) - 1; i >= 0; i-- {
		if !isOutcome(lines[i]) {
			continue
		}
		var o outcome
		_ = json.Unmarshal([]byte(lines[i]), &o)
		if o.Outcome != "success" {
			msg := o.Message
			if o.Description != "" {
				msg += ": " + o.Description
			}
			return UpResult{}, errors.New(msg)
		}
		return o.UpResult, nil
	}
	return UpResult{}, errNoResult
}

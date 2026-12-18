package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"webforge/internal/config"
	"webforge/internal/config/devcontainercli"
	"webforge/internal/core"
	"webforge/internal/workspace"
)

const testBase = `
defaults:
  image: example/base:1
  features:
    - ghcr.io/devcontainers/features/git:1
locked:
  resources:
    sizes:
      small:  { cpu: 2, memory: 4Gi, disk: 10Gi }
      medium: { cpu: 4, memory: 8Gi, disk: 20Gi }
    maxPerUser: 3
  idleTimeout: 30m
  network: isolated
  portVisibility: { default: private, max: org }
  runArgs: deny
overlay:
  devcontainer: true
`

func staticBase(t *testing.T) baseSource {
	b, err := config.ParseBase([]byte(testBase))
	if err != nil {
		t.Fatal(err)
	}
	return func(context.Context) (*config.Base, error) { return b, nil }
}

func TestResolverPolicy(t *testing.T) {
	p, err := resolverAdapter{base: staticBase(t)}.Policy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.MaxPerUser != 3 || len(p.Sizes) != 2 || p.Sizes[0].Key != "small" || p.Sizes[1].CPUs != 4 || p.Sizes[1].MemoryMB != 8192 {
		t.Fatalf("policy = %+v", p)
	}
}

func TestResolverAdapter(t *testing.T) {
	cases := []struct {
		name  string
		dc    string
		size  string
		check func(t *testing.T, r workspace.Resolved)
	}{
		{
			name: "no devcontainer boots on the default image",
			size: "small",
			check: func(t *testing.T, r workspace.Resolved) {
				if r.Image != "example/base:1" || r.CPUs != 2 || r.MemoryMB != 4096 || r.DiskGB != 10 {
					t.Fatalf("resolved = %+v", r)
				}
				if r.OnCreateCommand != "" || r.PostCreateCommand != "" || r.PostStartCommand != "" {
					t.Fatalf("unexpected commands: %+v", r)
				}
				var gen map[string]any
				if err := json.Unmarshal(r.DevcontainerJSON, &gen); err != nil || gen["image"] != "example/base:1" {
					t.Fatalf("generated = %s (%v)", r.DevcontainerJSON, err)
				}
			},
		},
		{
			name: "cpu above the locked size is capped and noted",
			dc:   `{"image":"node:22","hostRequirements":{"cpus":8,"memory":"32gb"}}`,
			size: "small",
			check: func(t *testing.T, r workspace.Resolved) {
				if r.Image != "node:22" || r.CPUs != 2 || r.MemoryMB != 4096 {
					t.Fatalf("resolved = %+v", r)
				}
				if !anyContains(r.Notes, "cap") {
					t.Fatalf("notes = %q", r.Notes)
				}
				f := field(r.Fields, "resources.cpu")
				if f.Layer != core.LayerPlatform || !strings.Contains(f.Note, "capped from 8 to 2") {
					t.Fatalf("cpu field = %+v", f)
				}
			},
		},
		{
			name: "runArgs under deny are ignored with a note",
			dc:   `{"image":"node:22","runArgs":["--privileged"],"privileged":true}`,
			size: "medium",
			check: func(t *testing.T, r workspace.Resolved) {
				if r.Privileged || len(r.Notes) == 0 {
					t.Fatalf("resolved = %+v", r)
				}
			},
		},
		{
			name: "lifecycle commands become shell strings",
			dc: `{"image":"node:22",
				"onCreateCommand":["npm","ci","--prefix","my dir"],
				"updateContentCommand":"make deps",
				"postCreateCommand":{"a":"echo a","b":["echo","b c"]},
				"postStartCommand":"echo started",
				"forwardPorts":[3000],
				"containerEnv":{"FOO":"bar"}}`,
			size: "small",
			check: func(t *testing.T, r workspace.Resolved) {
				if !strings.Contains(r.OnCreateCommand, "npm ci --prefix 'my dir'") || !strings.Contains(r.OnCreateCommand, "make deps") {
					t.Fatalf("onCreate = %q", r.OnCreateCommand)
				}
				if r.PostStartCommand != "echo started" {
					t.Fatalf("postStart = %q", r.PostStartCommand)
				}
				if !strings.Contains(r.PostCreateCommand, "echo a") || !strings.Contains(r.PostCreateCommand, "echo 'b c'") {
					t.Fatalf("postCreate = %q", r.PostCreateCommand)
				}
				if len(r.ForwardPorts) != 1 || r.ForwardPorts[0] != 3000 || r.Env["FOO"] != "bar" {
					t.Fatalf("ports/env = %v %v", r.ForwardPorts, r.Env)
				}
				if field(r.Fields, "image").Layer != core.LayerRepo {
					t.Fatalf("image layer = %+v", field(r.Fields, "image"))
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := workspace.ResolveInput{RepoFullName: "acme/app", Branch: "main", Size: tc.size}
			if tc.dc != "" {
				in.DevcontainerPath, in.DevcontainerJSON = ".devcontainer/devcontainer.json", []byte(tc.dc)
			}
			r, err := resolverAdapter{base: staticBase(t)}.Resolve(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, r)
		})
	}
}

// Secret values never reach the resolver; names still show on the user layer.
func TestResolverSecretsByNameOnly(t *testing.T) {
	r, err := resolverAdapter{base: staticBase(t)}.Resolve(context.Background(), workspace.ResolveInput{
		Size: "small", SecretNames: []string{"NPM_TOKEN"},
		Settings: core.UserSettings{DotfilesRepo: "https://example.com/me/dotfiles"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if f := field(r.Fields, "secrets"); f.Layer != core.LayerUser || f.Value != "NPM_TOKEN" {
		t.Fatalf("secrets field = %+v", f)
	}
	if f := field(r.Fields, "dotfiles"); f.Layer != core.LayerUser {
		t.Fatalf("dotfiles field = %+v", f)
	}
	if _, ok := r.Env["NPM_TOKEN"]; ok {
		t.Fatalf("env carries a secret placeholder: %v", r.Env)
	}
}

func TestResolverUnknownSize(t *testing.T) {
	if _, err := (resolverAdapter{base: staticBase(t)}).Resolve(context.Background(), workspace.ResolveInput{Size: "huge"}); err == nil {
		t.Fatal("want an error for an unknown size")
	}
}

// The generated shell strings must behave like the devcontainer CLI: argv is
// not re-split, parallel named commands all run and any failure fails the hook.
func TestShellStringsRun(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	cases := []struct {
		name   string
		cmd    config.Command
		ok     bool
		output []string
	}{
		{"shell", config.Command{Shell: "echo hi && echo there"}, true, []string{"hi", "there"}},
		{"argv keeps spaces", config.Command{Args: []string{"printf", "%s|", "a b", "$HOME"}}, true, []string{"a b|$HOME|"}},
		{"named all run", config.Command{Named: []config.NamedCommand{{Name: "x", Shell: "echo x"}, {Name: "y", Args: []string{"echo", "y"}}}}, true, []string{"x", "y"}},
		{"named failure fails", config.Command{Named: []config.NamedCommand{{Name: "x", Shell: "exit 3"}, {Name: "y", Shell: "echo y"}}}, false, []string{"y"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := shellString(tc.cmd)
			out, err := exec.Command(sh, "-c", s).CombinedOutput()
			if (err == nil) != tc.ok {
				t.Fatalf("%q: err=%v out=%s", s, err, out)
			}
			for _, w := range tc.output {
				if !strings.Contains(string(out), w) {
					t.Fatalf("%q: output %q lacks %q", s, out, w)
				}
			}
		})
	}
	if got := joinShell("a", ""); got != "a" {
		t.Fatalf("joinShell = %q", got)
	}
	out, err := exec.Command(sh, "-c", joinShell("false", "echo never")).CombinedOutput()
	if err == nil || strings.Contains(string(out), "never") {
		t.Fatalf("joinShell must stop on failure: %v %s", err, out)
	}
}

type fakeCLI struct {
	opts devcontainercli.BuildOpts
	file []byte
	err  error
}

func (f *fakeCLI) Build(_ context.Context, o devcontainercli.BuildOpts, out io.Writer) error {
	f.opts = o
	f.file, _ = os.ReadFile(o.ConfigPath)
	io.WriteString(out, "step 1\nstep 2\n")
	return f.err
}

func TestRunnerBuild(t *testing.T) {
	cli := &fakeCLI{}
	tmp := t.TempDir()
	r := runnerAdapter{cli: cli, tmpDir: tmp}
	var lines []string
	img, err := r.Build(context.Background(), workspace.BuildRequest{WorkspaceID: 42, DevcontainerJSON: []byte(`{"image":"x"}`)},
		func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if img != "localhost/webforge-ws-42:latest" || cli.opts.ImageName != img || string(cli.file) != `{"image":"x"}` {
		t.Fatalf("img=%s opts=%+v file=%s", img, cli.opts, cli.file)
	}
	if filepath.Base(cli.opts.ConfigPath) != "devcontainer.json" || !strings.HasPrefix(cli.opts.WorkspaceFolder, tmp) {
		t.Fatalf("opts = %+v", cli.opts)
	}
	if len(lines) != 2 || lines[1] != "step 2" {
		t.Fatalf("lines = %q", lines)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("temp dir not cleaned: %v", left)
	}

	cli.err = errors.New("boom")
	if _, err := r.Build(context.Background(), workspace.BuildRequest{WorkspaceID: 1, DevcontainerJSON: []byte(`{}`)}, func(string) {}); err == nil {
		t.Fatal("want the CLI error")
	}
	if _, err := r.Build(context.Background(), workspace.BuildRequest{WorkspaceID: 1}, func(string) {}); err == nil {
		t.Fatal("want an error without a generated config")
	}
}

func TestRunnerUpAddsTokens(t *testing.T) {
	var got core.ContainerSpec
	var published []int
	key := make([]byte, 32)
	r := runnerAdapter{
		run: func(_ context.Context, s core.ContainerSpec, publish []int) (string, error) {
			got, published = s, publish
			return "cid", nil
		},
		ports: func(_ context.Context, id int64) ([]core.Port, error) {
			if id != 7 {
				t.Fatalf("ports for %d", id)
			}
			return []core.Port{{Port: 3000}, {Port: 3100}, {Port: 5173}}, nil
		},
		key:    key,
		apiURL: "http://host.containers.internal:8080",
	}
	spec := core.ContainerSpec{Name: "w", Env: map[string]string{"WEBFORGE_WORKSPACE_ID": "7", "FOO": "bar"}}
	cid, err := r.Up(context.Background(), spec, func(string) {})
	if err != nil || cid != "cid" {
		t.Fatal(cid, err)
	}
	if got.Env["FOO"] != "bar" || got.Env["WEBFORGE_API_URL"] != "http://host.containers.internal:8080" ||
		got.Env["WEBFORGE_IDE_TOKEN"] == "" || got.Env["WEBFORGE_AGENT_TOKEN"] == "" ||
		got.Env["WEBFORGE_IDE_TOKEN"] == got.Env["WEBFORGE_AGENT_TOKEN"] {
		t.Fatalf("env = %v", got.Env)
	}
	// The IDE port plus every recorded port is published so the proxy can
	// reach it on rootless engines.
	if fmt.Sprint(published) != "[3100 3000 5173]" {
		t.Fatalf("published = %v", published)
	}
	if _, ok := spec.Env["WEBFORGE_IDE_TOKEN"]; ok {
		t.Fatal("Up mutated the caller's env map")
	}
	if _, err := r.Up(context.Background(), core.ContainerSpec{}, func(string) {}); err == nil {
		t.Fatal("want an error without a workspace id")
	}
}

func field(fs []core.ResolvedField, path string) core.ResolvedField {
	for _, f := range fs {
		if f.Path == path {
			return f
		}
	}
	return core.ResolvedField{}
}

func anyContains(ss []string, sub string) bool {
	for _, s := range ss {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestRunnerBuildImagePrefix(t *testing.T) {
	cli := &fakeCLI{}
	r := runnerAdapter{cli: cli, tmpDir: t.TempDir(), prefix: "wftest-integration-"}
	img, err := r.Build(context.Background(), workspace.BuildRequest{WorkspaceID: 9, DevcontainerJSON: []byte(`{}`)}, func(string) {})
	if err != nil || img != "localhost/wftest-integration-ws-9:latest" {
		t.Fatal(img, err)
	}
}

func TestEnginePrefix(t *testing.T) {
	for in, want := range map[string]string{"": "webforge-", "wftest-integration-": "wftest-integration-", "Bad Prefix": ""} {
		got, err := enginePrefix(in)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"webforge/internal/core"
)

// baseWith parses the handoff webforge.yml with text replacements applied.
func baseWith(t *testing.T, replace ...string) *Base {
	t.Helper()
	yml := strings.NewReplacer(replace...).Replace(handoffYML)
	b, err := ParseBase([]byte(yml))
	if err != nil {
		t.Fatalf("ParseBase: %v", err)
	}
	return b
}

func resolve(t *testing.T, b *Base, dc string, size string) Result {
	t.Helper()
	in := Input{Base: b, MachineSize: size}
	if dc != "" {
		in.Devcontainer, in.DevcontainerPath = []byte(dc), dcPath
	}
	r, err := Resolve(in)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return r
}

func field(t *testing.T, r Result, path string) core.ResolvedField {
	t.Helper()
	for _, f := range r.Fields {
		if f.Path == path {
			return f
		}
	}
	t.Fatalf("no field %q in %+v", path, r.Fields)
	return core.ResolvedField{}
}

func noField(t *testing.T, r Result, path string) {
	t.Helper()
	for _, f := range r.Fields {
		if f.Path == path {
			t.Errorf("unexpected field %+v", f)
		}
	}
}

func featureIDs(fs []Feature) string {
	ids := make([]string, len(fs))
	for i, f := range fs {
		ids[i] = f.ID
	}
	return strings.Join(ids, ",")
}

func portsString(ps []ForwardPort) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = fmt.Sprintf("%d:%s:%s", p.Port, p.Label, p.Layer)
	}
	return strings.Join(out, ",")
}

const (
	common = "ghcr.io/devcontainers/features/common-utils:2"
	git1   = "ghcr.io/devcontainers/features/git:1"
)

// Rule: no devcontainer.json -> the workspace boots on defaults.image.
func TestResolveNoDevcontainer(t *testing.T) {
	r := resolve(t, baseWith(t), "", "small")
	if r.Config.Image != "webforge/base:bookworm" || r.DevcontainerPath != "" {
		t.Errorf("image = %q path = %q", r.Config.Image, r.DevcontainerPath)
	}
	if f := field(t, r, "image"); f.Layer != core.LayerPlatform {
		t.Errorf("image field = %+v", f)
	}
	if featureIDs(r.Config.Features) != common+","+git1 {
		t.Errorf("features = %s", featureIDs(r.Config.Features))
	}
	if f := field(t, r, "features"); f.Layer != core.LayerPlatform || f.Value != "common-utils:2, git:1" {
		t.Errorf("features field = %+v", f)
	}
	if !hasNote(r.Notes, "No devcontainer.json") {
		t.Errorf("notes = %v", r.Notes)
	}
	if r.Resources != (Resources{Size: "small", CPUs: 2, MemoryMB: 4096, DiskGB: 10}) {
		t.Errorf("resources = %+v", r.Resources)
	}
}

// Rule: scalars in devcontainer.json replace the base value and are attributed to the repo.
func TestResolveScalarsReplace(t *testing.T) {
	r := resolve(t, baseWith(t), `{
		"image": "node:20-bookworm",
		"remoteUser": "node",
		"onCreateCommand": "make deps",
		"updateContentCommand": ["npm", "ci"],
		"postCreateCommand": {"a": "pnpm install", "b": ["go", "mod", "download"]},
		"postStartCommand": "echo up",
		"containerEnv": {"FOO": "bar"},
		"customizations": {"vscode": {"extensions": ["golang.go"]}}
	}`, "small")
	if r.Config.Image != "node:20-bookworm" || r.DevcontainerPath != dcPath {
		t.Errorf("image = %q path = %q", r.Config.Image, r.DevcontainerPath)
	}
	cases := []struct{ path, value string }{
		{"image", "node:20-bookworm"},
		{"remoteUser", "node"},
		{"onCreateCommand", "make deps"},
		{"updateContentCommand", "npm ci"},
		{"postCreateCommand", "a: pnpm install; b: go mod download"},
		{"postStartCommand", "echo up"},
		{"containerEnv", "FOO"},
		{"extensions", "golang.go"},
	}
	for _, c := range cases {
		if f := field(t, r, c.path); f.Layer != core.LayerRepo || f.Value != c.value {
			t.Errorf("%s = %+v, want repo %q", c.path, f, c.value)
		}
	}
	lc := r.Config.Lifecycle
	if lc.OnCreate.Shell != "make deps" || len(lc.UpdateContent.Args) != 2 || len(lc.PostCreate.Named) != 2 || lc.PostStart.Shell != "echo up" {
		t.Errorf("lifecycle = %+v", lc)
	}
}

// Rule: features merge, repo entries last, duplicates collapse to the repo's version.
func TestResolveFeatureMerge(t *testing.T) {
	cases := []struct {
		name   string
		repo   string
		want   string
		layer  core.Layer
		gitOpt string
	}{
		{"repo adds", `{"ghcr.io/devcontainers/features/go:1": {}}`,
			common + "," + git1 + ",ghcr.io/devcontainers/features/go:1", core.LayerRepo, "{}"},
		{"repo overrides version and options", `{"ghcr.io/devcontainers/features/git:2": {"ppa": false}, "ghcr.io/devcontainers/features/go:1": {}}`,
			common + ",ghcr.io/devcontainers/features/git:2,ghcr.io/devcontainers/features/go:1", core.LayerRepo, `{"ppa":false}`},
		{"same ref collapses", `{"ghcr.io/devcontainers/features/git:1": "latest"}`,
			common + "," + git1, core.LayerRepo, `"latest"`},
		{"digest ref collapses", `{"ghcr.io/devcontainers/features/git@sha256:abc": {}}`,
			common + ",ghcr.io/devcontainers/features/git@sha256:abc", core.LayerRepo, "{}"},
		{"no repo features", `{}`, common + "," + git1, core.LayerPlatform, "{}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := resolve(t, baseWith(t), `{"image": "x", "features": `+c.repo+`}`, "small")
			if got := featureIDs(r.Config.Features); got != c.want {
				t.Errorf("features = %s\nwant      %s", got, c.want)
			}
			if f := field(t, r, "features"); f.Layer != c.layer {
				t.Errorf("features layer = %s, want %s", f.Layer, c.layer)
			}
			for _, f := range r.Config.Features {
				if strings.Contains(f.ID, "/git") && string(f.Options) != c.gitOpt {
					t.Errorf("git options = %s, want %s", f.Options, c.gitOpt)
				}
			}
		})
	}
}

// Rule: features outside overlay.allowFeatures are dropped with a note; defaults are never filtered.
func TestResolveAllowFeatures(t *testing.T) {
	cases := []struct {
		name    string
		allow   string
		repo    string
		want    string
		dropped string
	}{
		{"glob matches nested paths", `allowFeatures: ["ghcr.io/devcontainers/*"]`,
			`{"ghcr.io/devcontainers/features/go:1": {}}`, common + "," + git1 + ",ghcr.io/devcontainers/features/go:1", ""},
		{"outside the glob is dropped", `allowFeatures: ["ghcr.io/devcontainers/*"]`,
			`{"ghcr.io/evil/miner:1": {}, "ghcr.io/devcontainers/features/go:1": {}}`,
			common + "," + git1 + ",ghcr.io/devcontainers/features/go:1", "ghcr.io/evil/miner:1"},
		{"untagged pattern matches tagged ref", `allowFeatures: ["ghcr.io/x/features/node"]`,
			`{"ghcr.io/x/features/node:1": {}}`, common + "," + git1 + ",ghcr.io/x/features/node:1", ""},
		{"empty list drops every repo feature", `allowFeatures: []`,
			`{"ghcr.io/devcontainers/features/go:1": {}}`, common + "," + git1, "ghcr.io/devcontainers/features/go:1"},
		{"absent list allows all", ``,
			`{"ghcr.io/anyone/thing:1": {}}`, common + "," + git1 + ",ghcr.io/anyone/thing:1", ""},
		{"local features are dropped", `allowFeatures: ["*"]`,
			`{"./local-feature": {}}`, common + "," + git1, "./local-feature"},
		{"dropped override keeps the default", `allowFeatures: ["ghcr.io/devcontainers/features/go*"]`,
			`{"ghcr.io/devcontainers/features/git:2": {}}`, common + "," + git1, "ghcr.io/devcontainers/features/git:2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := baseWith(t, `allowFeatures: ["ghcr.io/devcontainers/*"]`, c.allow)
			r := resolve(t, b, `{"image": "x", "features": `+c.repo+`}`, "small")
			if got := featureIDs(r.Config.Features); got != c.want {
				t.Errorf("features = %s\nwant      %s", got, c.want)
			}
			if c.dropped != "" {
				if !hasNote(r.Notes, c.dropped) {
					t.Errorf("notes %v should name %s", r.Notes, c.dropped)
				}
				if f := field(t, r, "features"); !strings.Contains(f.Note, c.dropped) {
					t.Errorf("features field note = %q", f.Note)
				}
			}
		})
	}
}

// Rule: forwardPorts merge, repo entries last, duplicates collapse to the repo's version (and label).
func TestResolveForwardPorts(t *testing.T) {
	b := baseWith(t, "ide: openvscode-server", "ide: openvscode-server\n  forwardPorts: [8080, 3000]")
	cases := []struct {
		name, repo, want string
		layer            core.Layer
	}{
		{"defaults only", ``, "8080::platform,3000::platform", core.LayerPlatform},
		{"repo adds and collapses", `"forwardPorts": [3000, 5432], "portsAttributes": {"3000": {"label": "web"}}`,
			"8080::platform,3000:web:repo,5432::repo", core.LayerRepo},
		{"repo duplicates itself", `"forwardPorts": [5432, 5432]`, "8080::platform,3000::platform,5432::repo", core.LayerRepo},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dc := `{"image": "x"` + map[bool]string{true: "", false: ", " + c.repo}[c.repo == ""] + `}`
			r := resolve(t, b, dc, "small")
			if got := portsString(r.Config.ForwardPorts); got != c.want {
				t.Errorf("ports = %s, want %s", got, c.want)
			}
			if f := field(t, r, "forwardPorts"); f.Layer != c.layer {
				t.Errorf("forwardPorts layer = %s", f.Layer)
			}
		})
	}
	r := resolve(t, b, `{"image": "x", "forwardPorts": [3000], "portsAttributes": {"3000": {"label": "web"}}}`, "small")
	if f := field(t, r, "forwardPorts"); f.Value != "8080, 3000 (web)" {
		t.Errorf("forwardPorts display = %q", f.Value)
	}
}

// Rule: a repo asking above a locked limit is capped, and the log says which field and why.
func TestResolveCaps(t *testing.T) {
	cases := []struct {
		name  string
		hr    string
		size  string
		want  Resources
		notes []string // field path that must be noted as capped
	}{
		{"cpu above medium", `{"cpus": 8}`, "medium", Resources{"medium", 4, 8192, 20}, []string{"resources.cpu"}},
		{"memory and storage above small", `{"memory": "16gb", "storage": "64gb"}`, "small", Resources{"small", 2, 4096, 10},
			[]string{"resources.memory", "resources.disk"}},
		{"within limits", `{"cpus": 2, "memory": "4gb", "storage": "10gb"}`, "small", Resources{"small", 2, 4096, 10}, nil},
		{"below limits gets the full size", `{"cpus": 1}`, "medium", Resources{"medium", 4, 8192, 20}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := resolve(t, baseWith(t), `{"image": "x", "hostRequirements": `+c.hr+`}`, c.size)
			if r.Resources != c.want {
				t.Errorf("resources = %+v, want %+v", r.Resources, c.want)
			}
			for _, p := range []string{"resources.cpu", "resources.memory", "resources.disk"} {
				f := field(t, r, p)
				if f.Layer != core.LayerPlatform {
					t.Errorf("%s layer = %s", p, f.Layer)
				}
				wantCap := false
				for _, n := range c.notes {
					wantCap = wantCap || n == p
				}
				if wantCap != strings.Contains(f.Note, "capped") {
					t.Errorf("%s note = %q, capped expected %v", p, f.Note, wantCap)
				}
				if wantCap && !hasNote(r.Notes, p) {
					t.Errorf("build log notes %v should name %s", r.Notes, p)
				}
			}
		})
	}
	r := resolve(t, baseWith(t), `{"image": "x", "hostRequirements": {"cpus": 8}}`, "medium")
	if n := field(t, r, "resources.cpu").Note; n != "capped from 8 to 4 (locked size medium)" {
		t.Errorf("cpu note = %q", n)
	}
}

// Rule: runArgs, privileged, capAdd, securityOpt and outside mounts are ignored unless the admin allows them.
func TestResolveRiskyFields(t *testing.T) {
	const risky = `{
		"image": "x",
		"runArgs": ["--net=host"],
		"privileged": true,
		"capAdd": ["SYS_ADMIN"],
		"securityOpt": ["seccomp=unconfined"],
		"workspaceMount": "source=/,target=/workspace,type=bind",
		"mounts": [
			"source=/var/run/docker.sock,target=/var/run/docker.sock,type=bind",
			"source=other-workspace-vol,target=/data,type=volume",
			"source=${localWorkspaceFolder}/../secrets,target=/s,type=bind",
			"source=${localWorkspaceFolder}/.cache,target=/cache,type=bind",
			{"source": "node_modules-${devcontainerId}", "target": "/w/node_modules", "type": "volume"},
			{"type": "tmpfs", "target": "/tmp/scratch"}
		]
	}`
	t.Run("deny", func(t *testing.T) {
		r := resolve(t, baseWith(t), risky, "small")
		m := r.Config
		if len(m.RunArgs) != 0 || m.Privileged || len(m.CapAdd) != 0 || len(m.SecurityOpt) != 0 || m.WorkspaceMount != "" {
			t.Errorf("risky fields leaked: %+v", m)
		}
		targets := []string{}
		for _, mt := range m.Mounts {
			targets = append(targets, mt.Target)
		}
		if strings.Join(targets, ",") != "/w/node_modules,/tmp/scratch" {
			t.Errorf("kept mounts = %v, want only workspace-scoped ones", targets)
		}
		for _, want := range []string{"runArgs", "privileged", "capAdd", "securityOpt", "workspaceMount", "/var/run/docker.sock", "other-workspace-vol", "../secrets", ".cache"} {
			if !hasNote(r.Notes, want) {
				t.Errorf("notes should mention %q: %v", want, r.Notes)
			}
		}
		for _, p := range []string{"runArgs", "privileged", "capAdd", "securityOpt", "mounts"} {
			if f := field(t, r, p); f.Layer != core.LayerPlatform || !strings.Contains(f.Note, "ignored") {
				t.Errorf("%s field = %+v", p, f)
			}
		}
		gen, err := r.GeneratedDevcontainer()
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"--net=host", "privileged", "SYS_ADMIN", "seccomp", "docker.sock", "other-workspace-vol", "secrets", "workspaceMount"} {
			if strings.Contains(string(gen), bad) {
				t.Errorf("generated config contains %q:\n%s", bad, gen)
			}
		}
	})
	t.Run("allow", func(t *testing.T) {
		r := resolve(t, baseWith(t, "runArgs: deny", "runArgs: allow"), risky, "small")
		m := r.Config
		if len(m.RunArgs) != 1 || !m.Privileged || len(m.CapAdd) != 1 || len(m.SecurityOpt) != 1 || len(m.Mounts) != 6 || m.WorkspaceMount == "" {
			t.Errorf("allowed fields missing: %+v", m)
		}
		if f := field(t, r, "runArgs"); f.Layer != core.LayerRepo || f.Value != "--net=host" || !strings.Contains(f.Note, "allowed") {
			t.Errorf("runArgs field = %+v", f)
		}
	})
	t.Run("nothing risky, nothing shown", func(t *testing.T) {
		r := resolve(t, baseWith(t), `{"image": "x"}`, "small")
		for _, p := range []string{"runArgs", "privileged", "capAdd", "securityOpt", "mounts"} {
			noField(t, r, p)
		}
	})
}

// Under deny, only mounts that cannot reach the host survive. A bind below the
// workspace is not one of them: the repo controls that path and can commit a
// symlink there, which the engine follows on the host.
func TestInsideWorkspace(t *testing.T) {
	cases := []struct {
		m    Mount
		want bool
	}{
		{Mount{Type: "tmpfs", Target: "/tmp/x"}, true},
		{Mount{Type: "volume", Source: "cache-${devcontainerId}"}, true},
		{Mount{Type: "volume", Source: "shared-cache"}, false},
		{Mount{Type: "bind", Source: "${localWorkspaceFolder}"}, true},
		{Mount{Type: "bind", Source: "${localWorkspaceFolder}/"}, true},
		{Mount{Type: "bind", Source: "${localWorkspaceFolder}/.cache"}, false},
		{Mount{Type: "bind", Source: "${localWorkspaceFolder}/../x"}, false},
		{Mount{Type: "bind", Source: "${localWorkspaceFolder}x"}, false},
		{Mount{Type: "bind", Source: "/etc"}, false},
		{Mount{Type: "", Source: "${localWorkspaceFolder}"}, false},
	}
	for _, c := range cases {
		if got := insideWorkspace(c.m); got != c.want {
			t.Errorf("insideWorkspace(%+v) = %v, want %v", c.m, got, c.want)
		}
	}
}

// Rule: overlay.devcontainer=false ignores the repo file entirely.
func TestResolveOverlayDisabled(t *testing.T) {
	b := baseWith(t, "devcontainer: true", "devcontainer: false")
	r := resolve(t, b, `{"image": "node:20", "postCreateCommand": "x", "features": {"ghcr.io/devcontainers/features/go:1": {}}}`, "small")
	if r.Config.Image != "webforge/base:bookworm" || !r.Config.Lifecycle.PostCreate.IsZero() || len(r.Config.Features) != 2 {
		t.Errorf("repo file leaked through: %+v", r.Config)
	}
	if r.DevcontainerPath != "" {
		t.Errorf("DevcontainerPath = %q, want empty when ignored", r.DevcontainerPath)
	}
	if !hasNote(r.Notes, "overlay.devcontainer") {
		t.Errorf("notes = %v", r.Notes)
	}
	if f := field(t, r, "image"); f.Layer != core.LayerPlatform || !strings.Contains(f.Note, "overlay.devcontainer") {
		t.Errorf("image field = %+v", f)
	}
}

// Build/compose-only repos fall back to defaults.image with a clear note.
func TestResolveUnsupportedFallsBack(t *testing.T) {
	for _, dc := range []string{`{"build": {"dockerfile": "Dockerfile"}}`, `{"dockerComposeFile": "c.yml", "service": "app"}`} {
		r := resolve(t, baseWith(t), dc, "small")
		if r.Config.Image != "webforge/base:bookworm" {
			t.Errorf("%s: image = %q", dc, r.Config.Image)
		}
		if !hasNote(r.Notes, "not supported in this version") || !hasNote(r.Notes, "defaults.image") {
			t.Errorf("%s: notes = %v", dc, r.Notes)
		}
		if f := field(t, r, "image"); f.Layer != core.LayerPlatform || !strings.Contains(f.Note, "not supported") {
			t.Errorf("%s: image field = %+v", dc, f)
		}
	}
}

// Locked fields always come from the platform layer.
func TestResolveLockedFields(t *testing.T) {
	r := resolve(t, baseWith(t), `{"image": "x", "hostRequirements": {"cpus": 1}}`, "medium")
	if r.IdleTimeout != 30*time.Minute || r.Network != "isolated" || r.PortVisibility.Max != core.VisOrg {
		t.Errorf("locked = %v %q %+v", r.IdleTimeout, r.Network, r.PortVisibility)
	}
	cases := []struct{ path, value string }{
		{"resources.cpu", "4 vCPU"},
		{"resources.memory", "8 GB"},
		{"resources.disk", "20 GB"},
		{"idleTimeout", "30m"},
		{"network", "isolated"},
		{"portVisibility", "private (max: org)"},
	}
	for _, c := range cases {
		f := field(t, r, c.path)
		if f.Layer != core.LayerPlatform || f.Value != c.value {
			t.Errorf("%s = %+v, want platform %q", c.path, f, c.value)
		}
		if !IsLocked(c.path) {
			t.Errorf("IsLocked(%q) = false", c.path)
		}
	}
	for _, p := range []string{"image", "features", "dotfiles"} {
		if IsLocked(p) {
			t.Errorf("IsLocked(%q) = true", p)
		}
	}
}

// User layer: lowest precedence; secrets are env, shown by name only.
func TestResolveUserLayer(t *testing.T) {
	in := Input{
		Base:             baseWith(t),
		MachineSize:      "small",
		Devcontainer:     []byte(`{"image": "x", "containerEnv": {"SHARED": "from-repo"}, "remoteEnv": {"R": "r"}}`),
		DevcontainerPath: dcPath,
		User: UserLayer{
			DotfilesRepo:    "https://github.com/kuya-carlo/dotfiles",
			DotfilesInstall: "./install.sh",
			Secrets: map[string]string{
				"GH_TOKEN": "ghp_supersecret",
				"SHARED":   "from-user",
				"bad-name": "x",
				"LEAK":     "pre${localEnv:WEBFORGE_DB_URL}post",
			},
		},
	}
	r, err := Resolve(in)
	if err != nil {
		t.Fatal(err)
	}
	if f := field(t, r, "dotfiles"); f.Layer != core.LayerUser || !strings.Contains(f.Value, "kuya-carlo/dotfiles") {
		t.Errorf("dotfiles = %+v", f)
	}
	if r.Dotfiles.Repo != in.User.DotfilesRepo || r.Dotfiles.Install != "./install.sh" {
		t.Errorf("Dotfiles = %+v", r.Dotfiles)
	}
	sf := field(t, r, "secrets")
	if sf.Layer != core.LayerUser || sf.Value != "GH_TOKEN, LEAK" {
		t.Errorf("secrets field = %+v", sf)
	}
	if !strings.Contains(sf.Note, "SHARED") {
		t.Errorf("shadowed secret should be noted on the field: %q", sf.Note)
	}
	if !hasNote(r.Notes, "bad-name") || !hasNote(r.Notes, "SHARED") {
		t.Errorf("notes = %v", r.Notes)
	}
	// Repo beats user on conflicts; secrets never reach fields or the generated file.
	env := r.Env()
	if env["SHARED"] != "from-repo" || env["GH_TOKEN"] != "ghp_supersecret" || env["R"] != "r" || env["LEAK"] != "prepost" {
		t.Errorf("Env() = %v", env)
	}
	if _, ok := r.Secrets["SHARED"]; ok {
		t.Error("shadowed secret must not be passed on")
	}
	gen, _ := r.GeneratedDevcontainer()
	all, _ := json.Marshal(r.Fields)
	for _, s := range []string{"ghp_supersecret", "from-user"} {
		if strings.Contains(string(all), s) || strings.Contains(string(gen), s) {
			t.Errorf("secret value %q leaked into fields or generated config", s)
		}
	}
}

func TestResolveErrors(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		want string
	}{
		{"nil base", Input{MachineSize: "small"}, "webforge.yml"},
		{"unknown size", Input{Base: baseWith(t), MachineSize: "huge"}, `unknown machine size "huge"; choose one of small, medium`},
		{"broken devcontainer", Input{Base: baseWith(t), MachineSize: "small", Devcontainer: []byte(`{"image": }`), DevcontainerPath: dcPath}, dcPath},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Resolve(c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestGeneratedDevcontainer(t *testing.T) {
	r := resolve(t, baseWith(t), `{
		// comment survives as nothing
		"name": "demo",
		"image": "node:20",
		"initializeCommand": "rm -rf ~",
		"build": {"dockerfile": "Dockerfile"},
		"features": {"ghcr.io/devcontainers/features/go:1": {"version": "1.26"}},
		"forwardPorts": [3000],
		"portsAttributes": {"3000": {"label": "web"}},
		"postCreateCommand": ["pnpm", "install"],
		"postStartCommand": {"a": "x", "b": "y"},
		"remoteUser": "node",
		"containerEnv": {"A": "1", "B": "${localEnv:HOME}"},
		"runArgs": ["--cpus=64"],
		"hostRequirements": {"cpus": 64}
	}`, "medium")
	gen, err := r.GeneratedDevcontainer()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(gen, &got); err != nil {
		t.Fatalf("generated config is not JSON: %v\n%s", err, gen)
	}
	for _, k := range []string{"initializeCommand", "build", "dockerFile", "dockerComposeFile", "hostRequirements"} {
		if _, ok := got[k]; ok {
			t.Errorf("generated config must not contain %q", k)
		}
	}
	if strings.Contains(string(gen), "localEnv") {
		t.Errorf("generated config contains localEnv: %s", gen)
	}
	if got["image"] != "node:20" || got["remoteUser"] != "node" || got["name"] != "demo" {
		t.Errorf("scalars = %v %v %v", got["image"], got["remoteUser"], got["name"])
	}
	// Features keep merged order; resource limits are enforced through trailing runArgs.
	if i, j, k := strings.Index(string(gen), "common-utils"), strings.Index(string(gen), "features/git"), strings.Index(string(gen), "features/go"); !(i < j && j < k) {
		t.Errorf("feature order wrong in %s", gen)
	}
	runArgs, _ := got["runArgs"].([]any)
	if fmt.Sprint(runArgs) != "[--cpus=4 --memory=8192m]" {
		t.Errorf("runArgs = %v, want platform limits only (repo runArgs denied)", runArgs)
	}
	// Round trip: the CLI-facing file parses back to the same merged config.
	back, err := ParseDevcontainer(gen, "generated")
	if err != nil {
		t.Fatal(err)
	}
	if back.Image != r.Config.Image || featureIDs(back.Features) != featureIDs(r.Config.Features) ||
		back.PostCreateCommand.Display() != "pnpm install" || back.PostStartCommand.Display() != "a: x; b: y" ||
		back.PortLabels[3000] != "web" || back.ContainerEnv["A"] != "1" {
		t.Errorf("round trip mismatch:\n%s\n%+v", gen, back)
	}

	// Admin-allowed repo runArgs come first so platform limits win (last flag wins).
	r = resolve(t, baseWith(t, "runArgs: deny", "runArgs: allow"), `{"image": "x", "runArgs": ["--cpus=64", "--name=demo"]}`, "small")
	gen, _ = r.GeneratedDevcontainer()
	_ = json.Unmarshal(gen, &got)
	if fmt.Sprint(got["runArgs"]) != "[--cpus=64 --name=demo --cpus=2 --memory=4096m]" {
		t.Errorf("runArgs = %v", got["runArgs"])
	}
}

func TestWriteGenerated(t *testing.T) {
	r := resolve(t, baseWith(t), "", "small")
	dir := t.TempDir()
	p, err := r.WriteGenerated(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p, dir) || !strings.HasSuffix(p, "devcontainer.json") {
		t.Errorf("path = %q", p)
	}
	r.Secrets = map[string]string{"A": "b"}
	sp, err := r.WriteSecretsFile(dir)
	if err != nil || !strings.HasPrefix(sp, dir) {
		t.Errorf("secrets file = %q, %v", sp, err)
	}
}

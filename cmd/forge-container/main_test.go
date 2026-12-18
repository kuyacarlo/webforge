package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestResolvePrintsGeneratedConfig(t *testing.T) {
	code, out, errOut := runCLI("resolve", "--base", "testdata/webforge.yml", "--repo", "testdata/repo", "--size", "medium")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var gen map[string]any
	if err := json.Unmarshal([]byte(out), &gen); err != nil {
		t.Fatalf("stdout is not the generated JSON: %v\n%s", err, out)
	}
	if gen["image"] != "mcr.microsoft.com/devcontainers/javascript-node:20" {
		t.Errorf("image = %v", gen["image"])
	}
	for _, want := range []string{"repo      image", "platform  resources.cpu", "capped from 8 to 4 (locked size medium)", "note: resources.cpu"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("report missing %q:\n%s", want, errOut)
		}
	}
}

func TestResolveWritesFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gen")
	code, out, errOut := runCLI("resolve", "--base", "testdata/webforge.yml", "--size", "small", "--out", dir, "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, `"fields"`) || !strings.Contains(out, "No devcontainer.json") {
		t.Errorf("json report = %s", out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "devcontainer.json"))
	if err != nil || !strings.Contains(string(b), "webforge/base:bookworm") {
		t.Errorf("generated file: %s, %v", b, err)
	}
}

func TestUsageErrors(t *testing.T) {
	cases := []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "usage"},
		{[]string{"frobnicate"}, 2, `unknown command "frobnicate"`},
		{[]string{"resolve", "--base", "testdata/webforge.yml", "--size", "huge"}, 1, `unknown machine size "huge"`},
		{[]string{"resolve", "--base", "missing.yml", "--size", "small"}, 1, "missing.yml"},
		{[]string{"up", "--workspace-folder", "/ws", "--docker-path", "podman"}, 1, "--config"},
		{[]string{"exec", "--workspace-folder", "/ws", "--config", "/c.json", "--docker-path", "podman"}, 1, "a command is required"},
	}
	for _, c := range cases {
		code, _, errOut := runCLI(c.args...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, stderr %q; want %d and %q", c.args, code, errOut, c.code, c.want)
		}
	}
}

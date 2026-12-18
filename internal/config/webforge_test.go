package config

import (
	"errors"
	"strings"
	"testing"
	"time"

	"webforge/internal/core"
)

// handoffYML is the webforge.yml shape from docs/HANDOFF.md.
const handoffYML = `
defaults:
  image: webforge/base:bookworm
  features:
    - ghcr.io/devcontainers/features/common-utils:2
    - ghcr.io/devcontainers/features/git:1
  ide: openvscode-server

locked:
  resources:
    sizes:
      small:  { cpu: 2, memory: 4Gi, disk: 10Gi }
      medium: { cpu: 4, memory: 8Gi, disk: 20Gi }
    maxPerUser: 2
  idleTimeout: 30m
  network: isolated
  portVisibility: { default: private, max: org }
  runArgs: deny

overlay:
  devcontainer: true
  allowFeatures: ["ghcr.io/devcontainers/*"]
`

func TestParseBaseHandoffShape(t *testing.T) {
	b, err := ParseBase([]byte(handoffYML))
	if err != nil {
		t.Fatalf("ParseBase: %v", err)
	}
	if b.Defaults.Image != "webforge/base:bookworm" {
		t.Errorf("image = %q", b.Defaults.Image)
	}
	if len(b.Defaults.Features) != 2 || b.Defaults.Features[1] != "ghcr.io/devcontainers/features/git:1" {
		t.Errorf("features = %v", b.Defaults.Features)
	}
	if b.Defaults.IDE != "openvscode-server" {
		t.Errorf("ide = %q", b.Defaults.IDE)
	}
	want := []Size{{"small", 2, 4096, 10}, {"medium", 4, 8192, 20}}
	if len(b.Locked.Sizes) != 2 || b.Locked.Sizes[0] != want[0] || b.Locked.Sizes[1] != want[1] {
		t.Errorf("sizes = %+v, want %+v (in file order)", b.Locked.Sizes, want)
	}
	if b.Locked.MaxPerUser != 2 || b.Locked.IdleTimeout != 30*time.Minute || b.Locked.Network != "isolated" {
		t.Errorf("locked = %+v", b.Locked)
	}
	if b.Locked.PortVisibility.Default != core.VisPrivate || b.Locked.PortVisibility.Max != core.VisOrg {
		t.Errorf("portVisibility = %+v", b.Locked.PortVisibility)
	}
	if b.Locked.RunArgs != PolicyDeny {
		t.Errorf("runArgs = %q", b.Locked.RunArgs)
	}
	if !b.Overlay.Devcontainer || len(b.Overlay.AllowFeatures) != 1 {
		t.Errorf("overlay = %+v", b.Overlay)
	}
	if s, ok := b.Size("medium"); !ok || s.CPUs != 4 {
		t.Errorf("Size(medium) = %+v, %v", s, ok)
	}
	if _, ok := b.Size("huge"); ok {
		t.Error("Size(huge) should not exist")
	}
}

func TestParseBaseDefaults(t *testing.T) {
	b, err := ParseBase([]byte(`
defaults: { image: alpine:3.20 }
locked:
  resources: { sizes: { small: { cpu: 0.5, memory: 512Mi, disk: 1Gi } } }
  idleTimeout: 1h
`))
	if err != nil {
		t.Fatalf("ParseBase: %v", err)
	}
	if b.Defaults.IDE != "openvscode-server" {
		t.Errorf("ide default = %q", b.Defaults.IDE)
	}
	if b.Locked.Network != "isolated" || b.Locked.RunArgs != PolicyDeny {
		t.Errorf("locked defaults = %+v", b.Locked)
	}
	if b.Locked.PortVisibility.Default != core.VisPrivate || b.Locked.PortVisibility.Max != core.VisPrivate {
		t.Errorf("portVisibility defaults = %+v", b.Locked.PortVisibility)
	}
	if !b.Overlay.Devcontainer || b.Overlay.AllowFeatures != nil {
		t.Errorf("overlay defaults = %+v (allowFeatures nil means allow all)", b.Overlay)
	}
	if got := b.Locked.Sizes[0]; got.CPUs != 0.5 || got.MemoryMB != 512 || got.DiskGB != 1 {
		t.Errorf("size = %+v", got)
	}
}

func TestParseBaseEmptyAllowList(t *testing.T) {
	b, err := ParseBase([]byte(`
defaults: { image: alpine }
locked: { resources: { sizes: { s: { cpu: 1, memory: 1Gi, disk: 1Gi } } }, idleTimeout: 5m }
overlay: { allowFeatures: [] }
`))
	if err != nil {
		t.Fatal(err)
	}
	if b.Overlay.AllowFeatures == nil || len(b.Overlay.AllowFeatures) != 0 {
		t.Errorf("explicit [] must stay an empty, non-nil list (deny all), got %#v", b.Overlay.AllowFeatures)
	}
}

func TestParseBaseValidation(t *testing.T) {
	const okLocked = "locked: { resources: { sizes: { s: { cpu: 1, memory: 1Gi, disk: 1Gi } } }, idleTimeout: 5m }\n"
	cases := []struct {
		name string
		yml  string
		want []string // substrings that must all appear in the error
	}{
		{"empty file", "", []string{"webforge.yml is empty"}},
		{"bad yaml", "defaults: [\n", []string{"line"}},
		{"top level not a map", "- a\n- b\n", []string{"top level must be a map"}},
		{"missing image", "defaults: {}\n" + okLocked, []string{"defaults.image: required"}},
		{"unknown top-level key", "defaults: { image: a }\n" + okLocked + "extra: 1\n", []string{"extra: unknown field", "defaults, locked, overlay"}},
		{"unknown nested key", "defaults: { image: a, imgae: b }\n" + okLocked, []string{"defaults.imgae: unknown field"}},
		{"no sizes", "defaults: { image: a }\nlocked: { idleTimeout: 5m }\n", []string{"locked.resources.sizes: required"}},
		{"bad memory", "defaults: { image: a }\nlocked: { resources: { sizes: { small: { cpu: 1, memory: 4XB, disk: 1Gi } } }, idleTimeout: 5m }\n",
			[]string{"locked.resources.sizes.small.memory", `"4XB" is not a size`}},
		{"zero cpu", "defaults: { image: a }\nlocked: { resources: { sizes: { small: { cpu: 0, memory: 1Gi, disk: 1Gi } } }, idleTimeout: 5m }\n",
			[]string{"locked.resources.sizes.small.cpu: must be greater than 0"}},
		{"cpu not a number", "defaults: { image: a }\nlocked: { resources: { sizes: { small: { cpu: lots, memory: 1Gi, disk: 1Gi } } }, idleTimeout: 5m }\n",
			[]string{"locked.resources.sizes.small.cpu", "must be a number"}},
		{"missing disk", "defaults: { image: a }\nlocked: { resources: { sizes: { small: { cpu: 1, memory: 1Gi } } }, idleTimeout: 5m }\n",
			[]string{"locked.resources.sizes.small.disk: required"}},
		{"bad idle timeout", "defaults: { image: a }\nlocked: { resources: { sizes: { s: { cpu: 1, memory: 1Gi, disk: 1Gi } } }, idleTimeout: soon }\n",
			[]string{"locked.idleTimeout", "duration like 30m"}},
		{"missing idle timeout", "defaults: { image: a }\nlocked: { resources: { sizes: { s: { cpu: 1, memory: 1Gi, disk: 1Gi } } } }\n",
			[]string{"locked.idleTimeout: required"}},
		{"bad visibility", "defaults: { image: a }\n" + strings.TrimSuffix(okLocked, " }\n") + ", portVisibility: { default: everyone } }\n",
			[]string{"locked.portVisibility.default", "private, org or public"}},
		{"default above max", "defaults: { image: a }\n" + strings.TrimSuffix(okLocked, " }\n") + ", portVisibility: { default: public, max: org } }\n",
			[]string{"locked.portVisibility.default", `"public" is above max "org"`}},
		{"bad runArgs policy", "defaults: { image: a }\n" + strings.TrimSuffix(okLocked, " }\n") + ", runArgs: maybe }\n",
			[]string{"locked.runArgs", "deny or allow"}},
		{"negative maxPerUser", "defaults: { image: a }\nlocked: { resources: { sizes: { s: { cpu: 1, memory: 1Gi, disk: 1Gi } }, maxPerUser: -1 }, idleTimeout: 5m }\n",
			[]string{"locked.resources.maxPerUser: must be 0 (no limit) or more"}},
		{"devcontainer not bool", "defaults: { image: a }\n" + okLocked + "overlay: { devcontainer: sometimes }\n",
			[]string{"overlay.devcontainer", "true or false"}},
		{"features not a list", "defaults: { image: a, features: ghcr.io/x }\n" + okLocked,
			[]string{"defaults.features: must be a list"}},
		{"unsupported ide", "defaults: { image: a, ide: vim }\n" + okLocked,
			[]string{"defaults.ide", "openvscode-server"}},
		{"bad default port", "defaults: { image: a, forwardPorts: [70000] }\n" + okLocked,
			[]string{"defaults.forwardPorts[0]", "1 to 65535"}},
		{"several problems at once", "defaults: {}\nlocked: { idleTimeout: x }\n",
			[]string{"3 problems", "defaults.image: required", "locked.resources.sizes: required", "locked.idleTimeout"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseBase([]byte(c.yml))
			if err == nil {
				t.Fatal("want error, got nil")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("want *ValidationError, got %T: %v", err, err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q\nmissing %q", err.Error(), w)
				}
			}
		})
	}
}

func TestValidationErrorHasLineNumbers(t *testing.T) {
	_, err := ParseBase([]byte("defaults:\n  image: a\n  bogus: 1\nlocked: { resources: { sizes: { s: { cpu: 1, memory: 1Gi, disk: 1Gi } } }, idleTimeout: 5m }\n"))
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Issues) != 1 {
		t.Fatalf("want one issue, got %v", err)
	}
	if ve.Issues[0].Line != 3 || ve.Issues[0].Path != "defaults.bogus" {
		t.Errorf("issue = %+v, want line 3 at defaults.bogus", ve.Issues[0])
	}
}

func TestMachines(t *testing.T) {
	b, err := ParseBase([]byte(handoffYML))
	if err != nil {
		t.Fatal(err)
	}
	got := b.Machines()
	if len(got) != 2 || got[0].Key != "small" || got[1].MemoryMB != 8192 || got[1].DiskGB != 20 {
		t.Errorf("Machines() = %+v", got)
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64 // bytes
		ok   bool
	}{
		{"4Gi", 4 << 30, true},
		{"512Mi", 512 << 20, true},
		{"4gb", 4 << 30, true},
		{"4GB", 4 << 30, true},
		{"4G", 4 << 30, true},
		{"1.5Gi", 3 << 29, true},
		{"1Ti", 1 << 40, true},
		{"2048", 2048, true},
		{"", 0, false},
		{"4XB", 0, false},
		{"-1Gi", 0, false},
		{"Gi", 0, false},
	}
	for _, c := range cases {
		got, err := parseBytes(c.in)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("parseBytes(%q) = %d, %v; want %d ok=%v", c.in, got, err, c.want, c.ok)
		}
	}
}

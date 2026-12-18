// Package config parses the admin's webforge.yml and a repo's devcontainer.json
// and resolves them, with the user layer, into one workspace config.
package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"webforge/internal/core"
)

// Base is a validated webforge.yml: the platform layer.
type Base struct {
	Defaults Defaults
	Locked   Locked
	Overlay  Overlay
}

// Defaults are platform values a repo's devcontainer.json may replace.
type Defaults struct {
	Image        string
	Features     []string // feature refs, e.g. ghcr.io/devcontainers/features/git:1
	ForwardPorts []int
	IDE          string
}

// Size is one machine size from locked.resources.sizes.
type Size struct {
	Key      string
	CPUs     float64
	MemoryMB int64
	DiskGB   int64
}

// Policy is the locked.runArgs switch for runArgs, privileged, capAdd and outside mounts.
type Policy string

const (
	PolicyDeny  Policy = "deny"
	PolicyAllow Policy = "allow"
)

// PortVisibility is the default visibility of new ports and the ceiling users may set.
type PortVisibility struct {
	Default core.Visibility
	Max     core.Visibility
}

// Locked values can never be overridden by a repo or a user.
type Locked struct {
	Sizes          []Size // file order
	MaxPerUser     int    // 0 = no limit
	IdleTimeout    time.Duration
	Network        string
	PortVisibility PortVisibility
	RunArgs        Policy
}

// Overlay controls how much of the repo's devcontainer.json is honored.
type Overlay struct {
	Devcontainer  bool
	AllowFeatures []string // globs; nil = allow all, empty = deny all
}

// Size returns the machine size with this key.
func (b *Base) Size(key string) (Size, bool) {
	for _, s := range b.Locked.Sizes {
		if s.Key == key {
			return s, true
		}
	}
	return Size{}, false
}

// Machines lists sizes as New workspace radio cards (Disabled is the caller's call).
func (b *Base) Machines() []core.MachineOption {
	out := make([]core.MachineOption, 0, len(b.Locked.Sizes))
	for _, s := range b.Locked.Sizes {
		out = append(out, core.MachineOption{Key: s.Key, CPUs: s.CPUs, MemoryMB: s.MemoryMB, DiskGB: s.DiskGB})
	}
	return out
}

// Issue is one validation problem, addressed by its dotted field path.
type Issue struct {
	Path string
	Line int
	Msg  string
}

func (i Issue) String() string {
	s := i.Msg
	if i.Path != "" {
		s = i.Path + ": " + s
	}
	if i.Line > 0 {
		s += fmt.Sprintf(" (line %d)", i.Line)
	}
	return s
}

// ValidationError lists every problem found, so the admin can fix them in one pass.
type ValidationError struct {
	File   string
	Issues []Issue
}

func (e *ValidationError) Error() string {
	if len(e.Issues) == 1 {
		return e.File + ": " + e.Issues[0].String()
	}
	lines := make([]string, len(e.Issues))
	for i, is := range e.Issues {
		lines[i] = "  - " + is.String()
	}
	return fmt.Sprintf("%s has %d problems:\n%s", e.File, len(e.Issues), strings.Join(lines, "\n"))
}

var visRank = map[core.Visibility]int{core.VisPrivate: 0, core.VisOrg: 1, core.VisPublic: 2}

// ParseBase parses and validates webforge.yml text.
func ParseBase(yml []byte) (*Base, error) {
	p := &yparser{}
	var doc yaml.Node
	if err := yaml.Unmarshal(yml, &doc); err != nil {
		p.add("", nil, "%s", strings.TrimPrefix(err.Error(), "yaml: "))
		return nil, p.err()
	}
	if len(doc.Content) == 0 {
		p.add("", nil, "webforge.yml is empty")
		return nil, p.err()
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		p.add("", root, "top level must be a map with defaults, locked and overlay")
		return nil, p.err()
	}

	b := &Base{}
	top := p.fields(root, "", "defaults", "locked", "overlay")

	// defaults: image is required, the rest is optional.
	d := p.fields(top["defaults"], "defaults", "image", "features", "forwardPorts", "ide")
	b.Defaults.Image = p.str(d["image"], "defaults.image")
	if b.Defaults.Image == "" {
		p.required("defaults.image", top["defaults"])
	}
	b.Defaults.Features = p.strList(d["features"], "defaults.features")
	for i, n := range p.list(d["forwardPorts"], "defaults.forwardPorts") {
		path := fmt.Sprintf("defaults.forwardPorts[%d]", i)
		if v, ok := p.integer(n, path); ok {
			if v < 1 || v > 65535 {
				p.add(path, n, "port %d is out of range; use 1 to 65535", v)
				continue
			}
			b.Defaults.ForwardPorts = append(b.Defaults.ForwardPorts, v)
		}
	}
	b.Defaults.IDE = p.str(d["ide"], "defaults.ide")
	switch b.Defaults.IDE {
	case "":
		b.Defaults.IDE = "openvscode-server"
	case "openvscode-server":
	default:
		p.add("defaults.ide", d["ide"], "%q is not supported; only openvscode-server is available", b.Defaults.IDE)
	}

	// locked: sizes and idle timeout are required; the rest has safe defaults.
	l := p.fields(top["locked"], "locked", "resources", "idleTimeout", "network", "portVisibility", "runArgs")
	r := p.fields(l["resources"], "locked.resources", "sizes", "maxPerUser")
	if r["sizes"] == nil {
		p.required("locked.resources.sizes", l["resources"])
	}
	for _, kv := range p.entries(r["sizes"], "locked.resources.sizes") {
		b.Locked.Sizes = append(b.Locked.Sizes, p.size(kv.key, kv.val))
	}
	if n := r["maxPerUser"]; n != nil {
		if v, ok := p.integer(n, "locked.resources.maxPerUser"); ok {
			if v < 0 {
				p.add("locked.resources.maxPerUser", n, "must be 0 (no limit) or more")
			}
			b.Locked.MaxPerUser = v
		}
	}
	if n := l["idleTimeout"]; n == nil {
		p.required("locked.idleTimeout", top["locked"])
	} else if s := p.str(n, "locked.idleTimeout"); s != "" {
		dur, err := time.ParseDuration(s)
		if err != nil || dur <= 0 {
			p.add("locked.idleTimeout", n, "%q is not a duration; use a duration like 30m or 2h", s)
		}
		b.Locked.IdleTimeout = dur
	}
	b.Locked.Network = p.str(l["network"], "locked.network")
	if b.Locked.Network == "" {
		b.Locked.Network = "isolated"
	}
	pv := p.fields(l["portVisibility"], "locked.portVisibility", "default", "max")
	b.Locked.PortVisibility.Default = p.vis(pv["default"], "locked.portVisibility.default")
	b.Locked.PortVisibility.Max = p.vis(pv["max"], "locked.portVisibility.max")
	if visRank[b.Locked.PortVisibility.Default] > visRank[b.Locked.PortVisibility.Max] {
		p.add("locked.portVisibility.default", pv["default"], "%q is above max %q", b.Locked.PortVisibility.Default, b.Locked.PortVisibility.Max)
	}
	switch v := Policy(p.str(l["runArgs"], "locked.runArgs")); v {
	case "":
		b.Locked.RunArgs = PolicyDeny
	case PolicyDeny, PolicyAllow:
		b.Locked.RunArgs = v
	default:
		p.add("locked.runArgs", l["runArgs"], "%q is not a policy; use deny or allow", v)
	}

	// overlay: devcontainer defaults to true; allowFeatures nil means allow all.
	o := p.fields(top["overlay"], "overlay", "devcontainer", "allowFeatures")
	b.Overlay.Devcontainer = true
	if n := o["devcontainer"]; n != nil {
		b.Overlay.Devcontainer = p.boolean(n, "overlay.devcontainer")
	}
	if n := o["allowFeatures"]; n != nil {
		b.Overlay.AllowFeatures = append([]string{}, p.strList(n, "overlay.allowFeatures")...)
	}

	if err := p.err(); err != nil {
		return nil, err
	}
	return b, nil
}

// yparser walks a yaml.Node tree and collects path-addressed issues.
type yparser struct{ issues []Issue }

type kv struct {
	key     string
	keyNode *yaml.Node
	val     *yaml.Node
}

func (p *yparser) add(path string, n *yaml.Node, format string, args ...any) {
	line := 0
	if n != nil {
		line = n.Line
	}
	p.issues = append(p.issues, Issue{Path: path, Line: line, Msg: fmt.Sprintf(format, args...)})
}

func (p *yparser) required(path string, parent *yaml.Node) { p.add(path, parent, "required") }

func (p *yparser) err() error {
	if len(p.issues) == 0 {
		return nil
	}
	return &ValidationError{File: "webforge.yml", Issues: p.issues}
}

func isNull(n *yaml.Node) bool { return n == nil || (n.Kind == yaml.ScalarNode && n.Tag == "!!null") }

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// entries returns a map node's pairs in file order.
func (p *yparser) entries(n *yaml.Node, path string) []kv {
	if isNull(n) {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		p.add(path, n, "must be a map")
		return nil
	}
	out := make([]kv, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, kv{n.Content[i].Value, n.Content[i], n.Content[i+1]})
	}
	return out
}

// fields returns a map node's values by key and flags keys not in allowed.
func (p *yparser) fields(n *yaml.Node, path string, allowed ...string) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	for _, e := range p.entries(n, path) {
		known := false
		for _, a := range allowed {
			known = known || a == e.key
		}
		if !known {
			p.add(join(path, e.key), e.keyNode, "unknown field; expected one of %s", strings.Join(allowed, ", "))
			continue
		}
		out[e.key] = e.val
	}
	return out
}

func (p *yparser) str(n *yaml.Node, path string) string {
	if isNull(n) {
		return ""
	}
	if n.Kind != yaml.ScalarNode {
		p.add(path, n, "must be a single value")
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func (p *yparser) list(n *yaml.Node, path string) []*yaml.Node {
	if isNull(n) {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		p.add(path, n, "must be a list")
		return nil
	}
	return n.Content
}

func (p *yparser) strList(n *yaml.Node, path string) []string {
	var out []string
	for i, c := range p.list(n, path) {
		if s := p.str(c, fmt.Sprintf("%s[%d]", path, i)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (p *yparser) number(n *yaml.Node, path string) (float64, bool) {
	s := p.str(n, path)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		p.add(path, n, "%q must be a number", s)
		return 0, false
	}
	return v, true
}

func (p *yparser) integer(n *yaml.Node, path string) (int, bool) {
	s := p.str(n, path)
	v, err := strconv.Atoi(s)
	if err != nil {
		p.add(path, n, "%q must be a whole number", s)
		return 0, false
	}
	return v, true
}

func (p *yparser) boolean(n *yaml.Node, path string) bool {
	switch p.str(n, path) {
	case "true":
		return true
	case "false":
		return false
	}
	p.add(path, n, "%q must be true or false", n.Value)
	return false
}

func (p *yparser) vis(n *yaml.Node, path string) core.Visibility {
	v := core.Visibility(p.str(n, path))
	if v == "" {
		return core.VisPrivate
	}
	if _, ok := visRank[v]; !ok {
		p.add(path, n, "%q is not a visibility; use private, org or public", v)
		return core.VisPrivate
	}
	return v
}

// size parses one locked.resources.sizes entry: cpu, memory and disk are all required.
func (p *yparser) size(key string, n *yaml.Node) Size {
	path := "locked.resources.sizes." + key
	f := p.fields(n, path, "cpu", "memory", "disk")
	s := Size{Key: key}
	if f["cpu"] == nil {
		p.required(path+".cpu", n)
	} else if v, ok := p.number(f["cpu"], path+".cpu"); ok {
		if v <= 0 {
			p.add(path+".cpu", f["cpu"], "must be greater than 0")
		}
		s.CPUs = v
	}
	s.MemoryMB = p.bytes(f["memory"], n, path+".memory") >> 20
	disk := p.bytes(f["disk"], n, path+".disk")
	if disk > 0 && disk < 1<<30 {
		p.add(path+".disk", f["disk"], "must be at least 1Gi")
	}
	s.DiskGB = disk >> 30
	return s
}

func (p *yparser) bytes(n, parent *yaml.Node, path string) int64 {
	if n == nil {
		p.required(path, parent)
		return 0
	}
	s := p.str(n, path)
	v, err := parseBytes(s)
	if err != nil || v == 0 {
		p.add(path, n, "%q is not a size; use a number with Mi or Gi, like 4Gi", s)
	}
	return v
}

// parseBytes reads sizes like 4Gi, 512Mi, 4gb (devcontainer style) or plain bytes.
// Every unit is 1024-based so 4G, 4GB and 4Gi agree.
func parseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	num, unit := s[:i], strings.ToLower(s[i:])
	v, err := strconv.ParseFloat(num, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%q is not a size", s)
	}
	shift := map[string]uint{"": 0, "b": 0, "k": 10, "kb": 10, "ki": 10, "kib": 10, "m": 20, "mb": 20, "mi": 20, "mib": 20,
		"g": 30, "gb": 30, "gi": 30, "gib": 30, "t": 40, "tb": 40, "ti": 40, "tib": 40}
	sh, ok := shift[unit]
	if !ok {
		return 0, fmt.Errorf("%q has an unknown unit", s)
	}
	return int64(v * float64(int64(1)<<sh)), nil
}

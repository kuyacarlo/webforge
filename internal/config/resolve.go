package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"webforge/internal/core"
)

// Input is everything Resolve needs for one workspace.
type Input struct {
	Base             *Base
	Devcontainer     []byte // nil when the repo has no devcontainer.json
	DevcontainerPath string // e.g. .devcontainer/devcontainer.json
	User             UserLayer
	MachineSize      string // key in locked.resources.sizes
}

// UserLayer is the lowest-precedence layer: dotfiles and secrets as env vars.
type UserLayer struct {
	DotfilesRepo    string
	DotfilesInstall string
	Secrets         map[string]string // env name -> value
}

// ForwardPort is one merged forwarded port with its label and source layer.
type ForwardPort struct {
	Port  int
	Label string
	Layer core.Layer
}

// Lifecycle holds the container-side lifecycle commands in run order.
type Lifecycle struct {
	OnCreate      Command
	UpdateContent Command
	PostCreate    Command
	PostStart     Command
}

// Resources are the locked limits of the chosen machine size.
type Resources struct {
	Size     string
	CPUs     float64
	MemoryMB int64
	DiskGB   int64
}

// Dotfiles is passed to @devcontainers/cli up as --dotfiles-* flags.
type Dotfiles struct {
	Repo    string
	Install string
}

// Merged is the resolved devcontainer config, before platform limits are added.
type Merged struct {
	Name            string
	Image           string
	Features        []Feature
	ForwardPorts    []ForwardPort
	PortsAttributes map[string]json.RawMessage
	ContainerEnv    map[string]string
	RemoteEnv       map[string]string
	Lifecycle       Lifecycle
	RemoteUser      string
	ContainerUser   string
	WorkspaceFolder string
	RunArgs         []string // repo runArgs, only when the admin allows them
	Privileged      bool
	CapAdd          []string
	SecurityOpt     []string
	Mounts          []Mount
	WorkspaceMount  string
	Init            *bool
	Customizations  json.RawMessage
	Extensions      []string
}

// Result is a resolved workspace config plus where each value came from.
type Result struct {
	Config           Merged
	Fields           []core.ResolvedField // rows for the Resolved config panel
	Resources        Resources
	IdleTimeout      time.Duration
	Network          string
	PortVisibility   PortVisibility
	IDE              string
	Dotfiles         Dotfiles
	Secrets          map[string]string // user secrets not shadowed by repo env; pass via --secrets-file
	DevcontainerPath string            // "" when no repo file was used
	Notes            []string          // build log lines: caps, ignored fields, fallbacks
}

// lockedPaths are fields a repo can never change; the UI shows a "locked" tag.
var lockedPaths = map[string]bool{
	"resources.cpu": true, "resources.memory": true, "resources.disk": true,
	"idleTimeout": true, "network": true, "portVisibility": true,
}

// IsLocked reports whether a ResolvedField path is set by locked: in webforge.yml.
func IsLocked(path string) bool { return lockedPaths[path] }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Resolve merges locked > repo > defaults > user into one config.
func Resolve(in Input) (Result, error) {
	b := in.Base
	if b == nil {
		return Result{}, errors.New("config: no webforge.yml base config loaded")
	}
	size, ok := b.Size(in.MachineSize)
	if !ok {
		keys := make([]string, len(b.Locked.Sizes))
		for i, s := range b.Locked.Sizes {
			keys[i] = s.Key
		}
		return Result{}, fmt.Errorf("unknown machine size %q; choose one of %s", in.MachineSize, strings.Join(keys, ", "))
	}

	r := Result{
		Resources:      Resources{Size: size.Key, CPUs: size.CPUs, MemoryMB: size.MemoryMB, DiskGB: size.DiskGB},
		IdleTimeout:    b.Locked.IdleTimeout,
		Network:        b.Locked.Network,
		PortVisibility: b.Locked.PortVisibility,
		IDE:            b.Defaults.IDE,
	}
	note := func(format string, args ...any) { r.Notes = append(r.Notes, fmt.Sprintf(format, args...)) }
	m := &r.Config

	// Platform defaults first; the repo layer replaces or extends them below.
	m.Image = b.Defaults.Image
	imageField := core.ResolvedField{Path: "image", Value: m.Image, Layer: core.LayerPlatform}
	for _, id := range b.Defaults.Features {
		m.Features = append(m.Features, Feature{ID: id, Options: json.RawMessage("{}")})
	}
	for _, p := range b.Defaults.ForwardPorts {
		m.ForwardPorts = append(m.ForwardPorts, ForwardPort{Port: p, Layer: core.LayerPlatform})
	}

	// Load the repo layer, unless the admin turned overlays off.
	var dc *Devcontainer
	switch {
	case in.Devcontainer == nil:
		note("No devcontainer.json found; using defaults.image %s", b.Defaults.Image)
	case !b.Overlay.Devcontainer:
		note("%s ignored: overlay.devcontainer is false in webforge.yml", in.DevcontainerPath)
		imageField.Note = "repo devcontainer.json ignored (overlay.devcontainer: false)"
	default:
		parsed, err := ParseDevcontainer(in.Devcontainer, in.DevcontainerPath)
		if err != nil {
			return Result{}, err
		}
		dc = parsed
		r.DevcontainerPath = in.DevcontainerPath
		r.Notes = append(r.Notes, dc.Notes...)
	}

	var riskyFields []core.ResolvedField
	featureField := core.ResolvedField{Path: "features", Layer: core.LayerPlatform}
	portLayer := core.LayerPlatform
	var capNotes map[string]string
	if dc != nil {
		// Scalars: repo replaces the base value.
		if dc.Image != "" {
			m.Image = dc.Image
			imageField = core.ResolvedField{Path: "image", Value: m.Image, Layer: core.LayerRepo}
		} else if dc.Unsupported {
			note("%s: falling back to defaults.image %s", dc.Path, b.Defaults.Image)
			imageField.Note = "repo build/compose config is not supported in this version"
		}
		m.Name, m.RemoteUser, m.ContainerUser, m.WorkspaceFolder = dc.Name, dc.RemoteUser, dc.ContainerUser, dc.WorkspaceFolder
		m.Init, m.Customizations, m.Extensions = dc.Init, dc.Customizations, dc.Extensions
		m.ContainerEnv, m.RemoteEnv, m.PortsAttributes = dc.ContainerEnv, dc.RemoteEnv, dc.PortsAttributes
		m.Lifecycle = Lifecycle{dc.OnCreateCommand, dc.UpdateContentCommand, dc.PostCreateCommand, dc.PostStartCommand}

		// Features: filter by allowFeatures, then merge with repo entries last.
		var dropped []string
		for _, f := range dc.Features {
			switch {
			case isLocalFeature(f.ID):
				dropped = append(dropped, f.ID)
				note("features: dropped %s: local features are not supported in this version", f.ID)
			case !featureAllowed(b.Overlay.AllowFeatures, f.ID):
				dropped = append(dropped, f.ID)
				note("features: dropped %s: not in overlay.allowFeatures", f.ID)
			default:
				m.Features = mergeFeature(m.Features, f)
				featureField.Layer = core.LayerRepo
			}
		}
		if len(dropped) > 0 {
			featureField.Note = "dropped " + strings.Join(dropped, ", ") + " (not allowed by webforge.yml)"
		}

		// forwardPorts: same merge rule; the repo's label wins.
		for _, p := range dc.ForwardPorts {
			m.ForwardPorts = mergePort(m.ForwardPorts, ForwardPort{Port: p, Label: dc.PortLabels[p], Layer: core.LayerRepo})
			portLayer = core.LayerRepo
		}

		capNotes = capResources(dc.HostRequirements, size, note)
		riskyFields = applyRiskPolicy(m, dc, b.Locked.RunArgs, note)
	}

	// User layer: lowest precedence, so repo env shadows a secret of the same name.
	r.Dotfiles = Dotfiles{Repo: scrubNoted(in.User.DotfilesRepo, "dotfiles repo", note), Install: scrubNoted(in.User.DotfilesInstall, "dotfiles install command", note)}
	var shadowed []string
	for _, name := range sortedKeys(in.User.Secrets) {
		val := in.User.Secrets[name]
		switch {
		case !envName.MatchString(name):
			note("secret %q skipped: not a valid environment variable name", name)
		case hasKey(m.ContainerEnv, name) || hasKey(m.RemoteEnv, name):
			shadowed = append(shadowed, name)
			note("secret %s is shadowed by the repo's devcontainer.json env (repo wins over user)", name)
		default:
			if r.Secrets == nil {
				r.Secrets = map[string]string{}
			}
			r.Secrets[name] = scrubNoted(val, "secret "+name, note)
		}
	}

	// Rows for the Resolved config panel, in reading order.
	featureField.Value = featureNames(m.Features)
	f := []core.ResolvedField{imageField, featureField}
	if len(m.ForwardPorts) > 0 {
		f = append(f, core.ResolvedField{Path: "forwardPorts", Value: portNames(m.ForwardPorts), Layer: portLayer})
	}
	lc := m.Lifecycle
	for _, c := range []struct {
		path string
		cmd  Command
	}{{"onCreateCommand", lc.OnCreate}, {"updateContentCommand", lc.UpdateContent}, {"postCreateCommand", lc.PostCreate}, {"postStartCommand", lc.PostStart}} {
		if !c.cmd.IsZero() {
			f = append(f, core.ResolvedField{Path: c.path, Value: c.cmd.Display(), Layer: core.LayerRepo})
		}
	}
	if m.RemoteUser != "" {
		f = append(f, core.ResolvedField{Path: "remoteUser", Value: m.RemoteUser, Layer: core.LayerRepo})
	}
	if len(m.ContainerEnv) > 0 {
		f = append(f, core.ResolvedField{Path: "containerEnv", Value: strings.Join(sortedKeys(m.ContainerEnv), ", "), Layer: core.LayerRepo})
	}
	if len(m.RemoteEnv) > 0 {
		f = append(f, core.ResolvedField{Path: "remoteEnv", Value: strings.Join(sortedKeys(m.RemoteEnv), ", "), Layer: core.LayerRepo})
	}
	if len(m.Extensions) > 0 {
		f = append(f, core.ResolvedField{Path: "extensions", Value: strings.Join(m.Extensions, ", "), Layer: core.LayerRepo})
	}
	f = append(f,
		core.ResolvedField{Path: "resources.cpu", Value: trimFloat(size.CPUs) + " vCPU", Layer: core.LayerPlatform, Note: capNotes["resources.cpu"]},
		core.ResolvedField{Path: "resources.memory", Value: formatMB(size.MemoryMB), Layer: core.LayerPlatform, Note: capNotes["resources.memory"]},
		core.ResolvedField{Path: "resources.disk", Value: fmt.Sprintf("%d GB", size.DiskGB), Layer: core.LayerPlatform, Note: capNotes["resources.disk"]},
		core.ResolvedField{Path: "idleTimeout", Value: formatDuration(b.Locked.IdleTimeout), Layer: core.LayerPlatform},
		core.ResolvedField{Path: "network", Value: b.Locked.Network, Layer: core.LayerPlatform},
		core.ResolvedField{Path: "portVisibility", Value: fmt.Sprintf("%s (max: %s)", b.Locked.PortVisibility.Default, b.Locked.PortVisibility.Max), Layer: core.LayerPlatform},
	)
	f = append(f, riskyFields...)
	if r.Dotfiles.Repo != "" {
		v := r.Dotfiles.Repo
		if r.Dotfiles.Install != "" {
			v += " (install: " + r.Dotfiles.Install + ")"
		}
		f = append(f, core.ResolvedField{Path: "dotfiles", Value: v, Layer: core.LayerUser})
	}
	if len(r.Secrets) > 0 || len(shadowed) > 0 {
		sf := core.ResolvedField{Path: "secrets", Value: strings.Join(sortedKeys(r.Secrets), ", "), Layer: core.LayerUser}
		if len(shadowed) > 0 {
			sf.Note = "shadowed by repo env: " + strings.Join(shadowed, ", ")
		}
		f = append(f, sf)
	}
	r.Fields = f
	return r, nil
}

// Env is the environment workspace processes see: secrets, then repo containerEnv, then remoteEnv.
func (r Result) Env() map[string]string {
	out := map[string]string{}
	for _, src := range []map[string]string{r.Secrets, r.Config.ContainerEnv, r.Config.RemoteEnv} {
		for k, v := range src {
			out[k] = v
		}
	}
	return out
}

// capResources notes every hostRequirement above the locked size; the size always wins.
func capResources(hr HostRequirements, size Size, note func(string, ...any)) map[string]string {
	out := map[string]string{}
	check := func(path, unit string, asked, limit float64) {
		if asked > limit {
			out[path] = fmt.Sprintf("capped from %s to %s (locked size %s)", trimFloat(asked), trimFloat(limit), size.Key)
			note("%s: repo hostRequirements asked for %s%s, capped to %s%s by locked size %s", path, trimFloat(asked), unit, trimFloat(limit), unit, size.Key)
		}
	}
	check("resources.cpu", " CPUs", hr.CPUs, size.CPUs)
	check("resources.memory", " MB", float64(hr.MemoryMB), float64(size.MemoryMB))
	check("resources.disk", " GB", float64(hr.StorageGB), float64(size.DiskGB))
	return out
}

// applyRiskPolicy copies runArgs, privileged, capAdd, securityOpt and mounts
// into m when the admin allows them; otherwise only workspace-scoped mounts survive.
func applyRiskPolicy(m *Merged, dc *Devcontainer, policy Policy, note func(string, ...any)) []core.ResolvedField {
	allow := policy == PolicyAllow
	var fields []core.ResolvedField
	add := func(path, value string, set bool) {
		if !set {
			return
		}
		if allow {
			fields = append(fields, core.ResolvedField{Path: path, Value: value, Layer: core.LayerRepo, Note: "allowed by locked.runArgs: allow"})
			note("%s %s allowed by locked.runArgs: allow", path, value)
			return
		}
		fields = append(fields, core.ResolvedField{Path: path, Value: "(none)", Layer: core.LayerPlatform, Note: "repo asked for " + value + "; ignored (locked.runArgs: deny)"})
		note("%s %s ignored: locked.runArgs is deny in webforge.yml", path, value)
	}
	add("runArgs", strings.Join(dc.RunArgs, " "), len(dc.RunArgs) > 0)
	add("privileged", "true", dc.Privileged)
	add("capAdd", strings.Join(dc.CapAdd, ", "), len(dc.CapAdd) > 0)
	add("securityOpt", strings.Join(dc.SecurityOpt, ", "), len(dc.SecurityOpt) > 0)
	add("workspaceMount", dc.WorkspaceMount, dc.WorkspaceMount != "")
	if allow {
		m.RunArgs, m.Privileged, m.CapAdd, m.SecurityOpt, m.WorkspaceMount = dc.RunArgs, dc.Privileged, dc.CapAdd, dc.SecurityOpt, dc.WorkspaceMount
	}

	// Mounts: workspace-scoped ones are always fine; the rest follow the policy.
	var ignored, kept []string
	for _, mt := range dc.Mounts {
		desc := mt.Source + " -> " + mt.Target
		if allow || insideWorkspace(mt) {
			m.Mounts = append(m.Mounts, mt)
			kept = append(kept, desc)
			continue
		}
		ignored = append(ignored, desc)
		note("mounts: ignored %s (%s): only the workspace folder, per-container volumes and tmpfs are allowed while locked.runArgs is deny", desc, mt.Type)
	}
	switch {
	case len(ignored) > 0:
		fields = append(fields, core.ResolvedField{Path: "mounts", Value: orNone(strings.Join(kept, ", ")), Layer: core.LayerPlatform,
			Note: "ignored " + strings.Join(ignored, ", ") + " (locked.runArgs: deny)"})
	case len(kept) > 0:
		mf := core.ResolvedField{Path: "mounts", Value: strings.Join(kept, ", "), Layer: core.LayerRepo}
		if allow {
			mf.Note = "allowed by locked.runArgs: allow"
		}
		fields = append(fields, mf)
	}
	return fields
}

// insideWorkspace allows a bind of the workspace folder itself, volumes named
// per container via ${devcontainerId}, and tmpfs. A bind below the workspace is
// not allowed: the repo can commit a symlink there and the engine follows it on
// the host. Everything else can reach the host or another workspace's data.
func insideWorkspace(mt Mount) bool {
	switch strings.ToLower(mt.Type) {
	case "tmpfs":
		return true
	case "volume":
		return strings.Contains(mt.Source, "${devcontainerId}")
	case "bind":
		rest, ok := strings.CutPrefix(mt.Source, "${localWorkspaceFolder}")
		return ok && (rest == "" || rest == "/")
	}
	return false
}

func isLocalFeature(id string) bool {
	return strings.HasPrefix(id, "./") || strings.HasPrefix(id, "../") || strings.HasPrefix(id, "/")
}

// untagged strips a feature ref's version tag or digest; URLs stay as they are.
func untagged(id string) string {
	if strings.HasPrefix(id, "https://") || strings.HasPrefix(id, "http://") {
		return id
	}
	if i := strings.Index(id, "@"); i >= 0 {
		id = id[:i]
	}
	slash := strings.LastIndex(id, "/")
	if c := strings.LastIndex(id, ":"); c > slash {
		id = id[:c]
	}
	return id
}

// featureKey identifies a feature regardless of version, so duplicates collapse.
func featureKey(id string) string { return strings.ToLower(untagged(id)) }

// mergeFeature drops any entry with the same key and appends f (repo entries last).
func mergeFeature(list []Feature, f Feature) []Feature {
	out := list[:0:0]
	for _, x := range list {
		if featureKey(x.ID) != featureKey(f.ID) {
			out = append(out, x)
		}
	}
	return append(out, f)
}

func mergePort(list []ForwardPort, p ForwardPort) []ForwardPort {
	out := list[:0:0]
	for _, x := range list {
		if x.Port != p.Port {
			out = append(out, x)
		}
	}
	return append(out, p)
}

// featureAllowed matches allowFeatures globs, where * also crosses "/".
// nil allows everything; an empty list allows nothing.
func featureAllowed(globs []string, id string) bool {
	if globs == nil {
		return true
	}
	for _, g := range globs {
		re := regexp.MustCompile("^" + strings.ReplaceAll(strings.ReplaceAll(regexp.QuoteMeta(g), `\*`, ".*"), `\?`, ".") + "$")
		if re.MatchString(id) || re.MatchString(untagged(id)) {
			return true
		}
	}
	return false
}

// scrubNoted removes ${localEnv:...} from a user-supplied value.
func scrubNoted(s, what string, note func(string, ...any)) string {
	if !hostEnvRef.MatchString(s) {
		return s
	}
	note("%s: removed ${localEnv:...} reference(s); the WebForge host's environment is never passed to workspaces", what)
	return hostEnvRef.ReplaceAllString(s, "")
}

func featureNames(fs []Feature) string {
	if len(fs) == 0 {
		return "(none)"
	}
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.ID[strings.LastIndex(f.ID, "/")+1:]
	}
	return strings.Join(names, ", ")
}

func portNames(ps []ForwardPort) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = strconv.Itoa(p.Port)
		if p.Label != "" {
			out[i] += " (" + p.Label + ")"
		}
	}
	return strings.Join(out, ", ")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func trimFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func formatMB(mb int64) string {
	if mb%1024 == 0 {
		return fmt.Sprintf("%d GB", mb/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}

// formatDuration prints 30m rather than Go's 30m0s.
func formatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

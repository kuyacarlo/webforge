package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/tailscale/hujson"

	"webforge/internal/core"
)

// DevcontainerPaths are tried in order, like @devcontainers/cli does.
var DevcontainerPaths = []string{".devcontainer/devcontainer.json", ".devcontainer.json"}

// Devcontainer is the subset of devcontainer.json that WebForge understands.
type Devcontainer struct {
	Path                 string
	Name                 string
	Image                string
	Features             []Feature // source order
	ForwardPorts         []int
	PortLabels           map[int]string
	PortsAttributes      map[string]json.RawMessage // passed through to the CLI
	ContainerEnv         map[string]string
	RemoteEnv            map[string]string
	OnCreateCommand      Command
	UpdateContentCommand Command
	PostCreateCommand    Command
	PostStartCommand     Command
	RemoteUser           string
	ContainerUser        string
	WorkspaceFolder      string
	HostRequirements     HostRequirements
	RunArgs              []string
	Privileged           bool
	CapAdd               []string
	SecurityOpt          []string
	Mounts               []Mount
	WorkspaceMount       string
	Init                 *bool
	Customizations       json.RawMessage
	Extensions           []string // customizations.vscode.extensions, for display
	Unsupported          bool     // build/compose only: no usable image
	Notes                []string // ignored or rewritten parts, for the build log
}

// Feature is one devcontainer feature reference with its options as written.
type Feature struct {
	ID      string
	Options json.RawMessage
}

// HostRequirements are the repo's minimums, converted to WebForge units.
type HostRequirements struct {
	CPUs      float64
	MemoryMB  int64
	StorageGB int64
}

// Mount is one entry of "mounts", in string or object form.
type Mount struct {
	Type   string
	Source string
	Target string
	Raw    json.RawMessage
}

// rawDC mirrors devcontainer.json for decoding; commands and lists are decoded by hand.
type rawDC struct {
	Name                 string                     `json:"name"`
	Image                string                     `json:"image"`
	Build                json.RawMessage            `json:"build"`
	DockerFile           string                     `json:"dockerFile"`
	DockerComposeFile    json.RawMessage            `json:"dockerComposeFile"`
	Features             json.RawMessage            `json:"features"`
	ForwardPorts         []json.RawMessage          `json:"forwardPorts"`
	PortsAttributes      map[string]json.RawMessage `json:"portsAttributes"`
	ContainerEnv         map[string]string          `json:"containerEnv"`
	RemoteEnv            map[string]*string         `json:"remoteEnv"`
	OnCreateCommand      json.RawMessage            `json:"onCreateCommand"`
	UpdateContentCommand json.RawMessage            `json:"updateContentCommand"`
	PostCreateCommand    json.RawMessage            `json:"postCreateCommand"`
	PostStartCommand     json.RawMessage            `json:"postStartCommand"`
	PostAttachCommand    json.RawMessage            `json:"postAttachCommand"`
	InitializeCommand    json.RawMessage            `json:"initializeCommand"`
	AppPort              json.RawMessage            `json:"appPort"`
	RemoteUser           string                     `json:"remoteUser"`
	ContainerUser        string                     `json:"containerUser"`
	WorkspaceFolder      string                     `json:"workspaceFolder"`
	WorkspaceMount       string                     `json:"workspaceMount"`
	RunArgs              []string                   `json:"runArgs"`
	Privileged           bool                       `json:"privileged"`
	CapAdd               []string                   `json:"capAdd"`
	SecurityOpt          []string                   `json:"securityOpt"`
	Mounts               []json.RawMessage          `json:"mounts"`
	Init                 *bool                      `json:"init"`
	Customizations       json.RawMessage            `json:"customizations"`
	HostRequirements     struct {
		CPUs    float64         `json:"cpus"`
		Memory  string          `json:"memory"`
		Storage string          `json:"storage"`
		GPU     json.RawMessage `json:"gpu"`
	} `json:"hostRequirements"`
}

// FindDevcontainer tries DevcontainerPaths with fetch. A missing file
// (core.ErrNotFound or fs.ErrNotExist) is not an error: path comes back "".
func FindDevcontainer(fetch func(path string) ([]byte, error)) ([]byte, string, error) {
	for _, p := range DevcontainerPaths {
		b, err := fetch(p)
		if errors.Is(err, core.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("read %s: %w", p, err)
		}
		return b, p, nil
	}
	return nil, "", nil
}

// ParseDevcontainer parses devcontainer.json as JSONC (comments, trailing commas).
// Errors name the file path and the field.
func ParseDevcontainer(data []byte, path string) (*Devcontainer, error) {
	std, err := hujson.Standardize(bytes.TrimPrefix(data, []byte("\uFEFF")))
	if err != nil {
		return nil, fmt.Errorf("%s: %s", path, strings.TrimPrefix(err.Error(), "hujson: "))
	}
	if t := bytes.TrimSpace(std); len(t) == 0 || t[0] != '{' {
		return nil, fmt.Errorf("%s: must be a JSON object", path)
	}

	// Strip ${localEnv:...} before anything reads the values.
	clean, scrubbed, err := scrubJSON(std)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	var r rawDC
	if err := json.Unmarshal(clean, &r); err != nil {
		return nil, fmt.Errorf("%s: %s", path, describeJSONError(err))
	}

	dc := &Devcontainer{
		Path: path, Name: r.Name, Image: r.Image, PortsAttributes: r.PortsAttributes,
		ContainerEnv: r.ContainerEnv, RemoteUser: r.RemoteUser, ContainerUser: r.ContainerUser,
		WorkspaceFolder: r.WorkspaceFolder, WorkspaceMount: r.WorkspaceMount,
		RunArgs: r.RunArgs, Privileged: r.Privileged, CapAdd: r.CapAdd, SecurityOpt: r.SecurityOpt,
		Init: r.Init, Customizations: r.Customizations,
	}
	note := func(format string, args ...any) { dc.Notes = append(dc.Notes, fmt.Sprintf(format, args...)) }
	if scrubbed > 0 {
		note("%s: removed %d ${localEnv:...} reference(s); the WebForge host's environment is never passed to workspaces", path, scrubbed)
	}

	// Image sources other than "image" are out of scope for the PoC.
	if present(r.Build) || r.DockerFile != "" {
		note("%s: build/dockerFile is not supported in this version; set \"image\" instead", path)
	}
	if present(r.DockerComposeFile) {
		note("%s: docker-compose dev containers are not supported in this version", path)
	}
	dc.Unsupported = dc.Image == "" && (present(r.Build) || r.DockerFile != "" || present(r.DockerComposeFile))
	if present(r.InitializeCommand) {
		note("initializeCommand ignored: it would run on the WebForge host, not in the workspace")
	}
	if present(r.AppPort) {
		note("appPort ignored: use forwardPorts")
	}
	if present(r.PostAttachCommand) {
		note("postAttachCommand is not supported in this version; use postStartCommand")
	}

	// Features keep source order so "repo entries last" is well defined.
	if dc.Features, err = parseFeatures(r.Features); err != nil {
		return nil, fmt.Errorf("%s: features: %v", path, err)
	}

	// Lifecycle commands accept string, array or object forms.
	cmds := []struct {
		name string
		raw  json.RawMessage
		dst  *Command
	}{
		{"onCreateCommand", r.OnCreateCommand, &dc.OnCreateCommand},
		{"updateContentCommand", r.UpdateContentCommand, &dc.UpdateContentCommand},
		{"postCreateCommand", r.PostCreateCommand, &dc.PostCreateCommand},
		{"postStartCommand", r.PostStartCommand, &dc.PostStartCommand},
	}
	for _, c := range cmds {
		if *c.dst, err = parseCommand(c.raw); err != nil {
			return nil, fmt.Errorf("%s: %s: %v", path, c.name, err)
		}
	}

	// Env: null in remoteEnv means "unset", so drop it.
	for k, v := range r.RemoteEnv {
		if v != nil {
			if dc.RemoteEnv == nil {
				dc.RemoteEnv = map[string]string{}
			}
			dc.RemoteEnv[k] = *v
		}
	}

	// Ports: numbers or "localhost:N"; other hosts (compose services) are noted.
	for _, raw := range r.ForwardPorts {
		if p, ok := parsePort(raw); ok {
			dc.ForwardPorts = append(dc.ForwardPorts, p)
		} else {
			note("forwardPorts %s ignored: only ports 1-65535 on the workspace container are supported in this version", raw)
		}
	}
	for k, raw := range r.PortsAttributes {
		var a struct {
			Label string `json:"label"`
		}
		if p, err := strconv.Atoi(k); err == nil && json.Unmarshal(raw, &a) == nil && a.Label != "" {
			if dc.PortLabels == nil {
				dc.PortLabels = map[int]string{}
			}
			dc.PortLabels[p] = a.Label
		}
	}

	// hostRequirements: unparseable values are ignored with a note, not fatal.
	hr := r.HostRequirements
	dc.HostRequirements.CPUs = hr.CPUs
	if hr.Memory != "" {
		if v, err := parseBytes(hr.Memory); err == nil {
			dc.HostRequirements.MemoryMB = v >> 20
		} else {
			note("hostRequirements.memory %q is not a size; ignored", hr.Memory)
		}
	}
	if hr.Storage != "" {
		if v, err := parseBytes(hr.Storage); err == nil {
			dc.HostRequirements.StorageGB = v >> 30
		} else {
			note("hostRequirements.storage %q is not a size; ignored", hr.Storage)
		}
	}
	if present(hr.GPU) && string(hr.GPU) != "false" {
		note("hostRequirements.gpu ignored: GPUs are not supported in this version")
	}

	for i, raw := range r.Mounts {
		m, err := parseMount(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: mounts[%d]: %v", path, i, err)
		}
		dc.Mounts = append(dc.Mounts, m)
	}

	var cz struct {
		VSCode struct {
			Extensions []string `json:"extensions"`
		} `json:"vscode"`
	}
	if present(r.Customizations) && json.Unmarshal(r.Customizations, &cz) == nil {
		dc.Extensions = cz.VSCode.Extensions
	}
	return dc, nil
}

func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

// describeJSONError turns a type error into "field: must be a string, got number".
func describeJSONError(err error) string {
	var te *json.UnmarshalTypeError
	if !errors.As(err, &te) {
		return err.Error()
	}
	want := "a " + te.Type.String()
	switch te.Type.Kind() {
	case reflect.String:
		want = "a string"
	case reflect.Float64, reflect.Int:
		want = "a number"
	case reflect.Bool:
		want = "true or false"
	case reflect.Slice:
		want = "a list"
	case reflect.Map, reflect.Struct:
		want = "an object"
	}
	return fmt.Sprintf("%s: must be %s, got %s", te.Field, want, te.Value)
}

var hostEnvRef = regexp.MustCompile(`\$\{(localEnv|env):[^}]*\}`)

// scrubJSON re-emits JSON in source order with ${localEnv:..}/${env:..} removed
// from every key and string, and counts how many were removed.
func scrubJSON(in []byte) ([]byte, int, error) {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.UseNumber()
	var buf bytes.Buffer
	type frame struct {
		obj bool
		n   int
	}
	var stack []frame
	hits := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return buf.Bytes(), hits, nil
		}
		if err != nil {
			return nil, 0, err
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			buf.WriteByte(byte(d))
			stack = stack[:len(stack)-1]
			continue
		}
		if len(stack) > 0 {
			top := &stack[len(stack)-1]
			switch {
			case top.obj && top.n%2 == 1:
				buf.WriteByte(':')
			case top.n > 0:
				buf.WriteByte(',')
			}
			top.n++
		}
		switch t := tok.(type) {
		case json.Delim:
			buf.WriteByte(byte(t))
			stack = append(stack, frame{obj: t == '{'})
		case string:
			hits += len(hostEnvRef.FindAllStringIndex(t, -1))
			b, _ := json.Marshal(hostEnvRef.ReplaceAllString(t, ""))
			buf.Write(b)
		case json.Number:
			buf.WriteString(t.String())
		case bool:
			buf.WriteString(strconv.FormatBool(t))
		case nil:
			buf.WriteString("null")
		}
	}
}

// orderedObject returns an object's members in source order.
func orderedObject(raw json.RawMessage) ([]string, []json.RawMessage, error) {
	if !present(raw) {
		return nil, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, errors.New("must be an object")
	}
	var keys []string
	var vals []json.RawMessage
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		keys = append(keys, t.(string))
		vals = append(vals, v)
	}
	return keys, vals, nil
}

func parseFeatures(raw json.RawMessage) ([]Feature, error) {
	keys, vals, err := orderedObject(raw)
	if err != nil {
		return nil, err
	}
	out := make([]Feature, 0, len(keys))
	for i, k := range keys {
		out = append(out, Feature{ID: k, Options: vals[i]})
	}
	return out, nil
}

func parsePort(raw json.RawMessage) (int, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimPrefix(strings.TrimPrefix(s, "localhost:"), "127.0.0.1:")
	} else {
		s = string(raw)
	}
	p, err := strconv.Atoi(s)
	return p, err == nil && p >= 1 && p <= 65535
}

// parseMount reads "type=bind,source=a,target=b" or {"type","source","target"}.
func parseMount(raw json.RawMessage) (Mount, error) {
	m := Mount{Raw: raw}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		for _, part := range strings.Split(s, ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
			switch strings.ToLower(k) {
			case "type":
				m.Type = v
			case "source", "src":
				m.Source = v
			case "target", "destination", "dst":
				m.Target = v
			}
		}
		return m, nil
	}
	var o struct {
		Type   string `json:"type"`
		Source string `json:"source"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return m, errors.New("must be a string or an object with type, source and target")
	}
	m.Type, m.Source, m.Target = o.Type, o.Source, o.Target
	return m, nil
}

// Command is a lifecycle command: one shell string, one argv, or named parallel commands.
type Command struct {
	Shell string
	Args  []string
	Named []NamedCommand
}

// NamedCommand is one entry of the object form; it is a string or an argv.
type NamedCommand struct {
	Name  string
	Shell string
	Args  []string
}

// IsZero reports whether no command is set.
func (c Command) IsZero() bool { return c.Shell == "" && len(c.Args) == 0 && len(c.Named) == 0 }

// Display is the one-line form for the UI and build log.
func (c Command) Display() string {
	switch {
	case c.Shell != "":
		return c.Shell
	case len(c.Args) > 0:
		return quoteArgs(c.Args)
	}
	parts := make([]string, len(c.Named))
	for i, n := range c.Named {
		v := n.Shell
		if v == "" {
			v = quoteArgs(n.Args)
		}
		parts[i] = n.Name + ": " + v
	}
	return strings.Join(parts, "; ")
}

func quoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'$`\\|&;<>()*?") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		out[i] = a
	}
	return strings.Join(out, " ")
}

func (c *Command) UnmarshalJSON(b []byte) error {
	cmd, err := parseCommand(b)
	*c = cmd
	return err
}

func (c Command) MarshalJSON() ([]byte, error) {
	switch {
	case c.Shell != "":
		return json.Marshal(c.Shell)
	case len(c.Args) > 0:
		return json.Marshal(c.Args)
	case len(c.Named) == 0:
		return []byte("null"), nil
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, n := range c.Named {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, _ := json.Marshal(n.Name)
		var v []byte
		if n.Shell != "" {
			v, _ = json.Marshal(n.Shell)
		} else {
			v, _ = json.Marshal(n.Args)
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func parseCommand(raw json.RawMessage) (Command, error) {
	raw = bytes.TrimSpace(raw)
	if !present(raw) {
		return Command{}, nil
	}
	if shell, args, ok := shellOrArgs(raw); ok {
		return Command{Shell: shell, Args: args}, nil
	}
	if raw[0] != '{' {
		return Command{}, errors.New("must be a string, array or object")
	}
	keys, vals, err := orderedObject(raw)
	if err != nil {
		return Command{}, err
	}
	var c Command
	for i, k := range keys {
		shell, args, ok := shellOrArgs(vals[i])
		if !ok {
			return Command{}, fmt.Errorf("%q must be a string or array of strings", k)
		}
		c.Named = append(c.Named, NamedCommand{Name: k, Shell: shell, Args: args})
	}
	return c, nil
}

func shellOrArgs(raw json.RawMessage) (string, []string, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil, true
	}
	var a []string
	if json.Unmarshal(raw, &a) == nil {
		return "", a, true
	}
	return "", nil, false
}

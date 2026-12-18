package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// generated is the devcontainer.json handed to @devcontainers/cli. It is built
// only from resolved values, so repo-only keys such as initializeCommand, build
// or dockerComposeFile can never reach the CLI.
type generated struct {
	Name                 string                     `json:"name,omitempty"`
	Image                string                     `json:"image"`
	Features             orderedFeatures            `json:"features,omitempty"`
	ForwardPorts         []int                      `json:"forwardPorts,omitempty"`
	PortsAttributes      map[string]json.RawMessage `json:"portsAttributes,omitempty"`
	ContainerEnv         map[string]string          `json:"containerEnv,omitempty"`
	RemoteEnv            map[string]string          `json:"remoteEnv,omitempty"`
	OnCreateCommand      *Command                   `json:"onCreateCommand,omitempty"`
	UpdateContentCommand *Command                   `json:"updateContentCommand,omitempty"`
	PostCreateCommand    *Command                   `json:"postCreateCommand,omitempty"`
	PostStartCommand     *Command                   `json:"postStartCommand,omitempty"`
	RemoteUser           string                     `json:"remoteUser,omitempty"`
	ContainerUser        string                     `json:"containerUser,omitempty"`
	WorkspaceFolder      string                     `json:"workspaceFolder,omitempty"`
	WorkspaceMount       string                     `json:"workspaceMount,omitempty"`
	RunArgs              []string                   `json:"runArgs"`
	Privileged           bool                       `json:"privileged,omitempty"`
	CapAdd               []string                   `json:"capAdd,omitempty"`
	SecurityOpt          []string                   `json:"securityOpt,omitempty"`
	Mounts               []json.RawMessage          `json:"mounts,omitempty"`
	Init                 *bool                      `json:"init,omitempty"`
	Customizations       json.RawMessage            `json:"customizations,omitempty"`
}

// orderedFeatures marshals as a JSON object in merge order.
type orderedFeatures []Feature

func (fs orderedFeatures) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, _ := json.Marshal(f.ID)
		buf.Write(k)
		buf.WriteByte(':')
		opts := f.Options
		if !present(opts) {
			opts = json.RawMessage("{}")
		}
		buf.Write(opts)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func cmdPtr(c Command) *Command {
	if c.IsZero() {
		return nil
	}
	return &c
}

// GeneratedDevcontainer returns the devcontainer.json for @devcontainers/cli.
// Locked CPU and memory limits are appended to runArgs last, so they win over
// any repo runArgs the admin allowed. Secrets are not included; pass them with
// --secrets-file (see WriteSecretsFile).
func (r Result) GeneratedDevcontainer() ([]byte, error) {
	m := r.Config
	g := generated{
		Name: m.Name, Image: m.Image, Features: m.Features,
		PortsAttributes: m.PortsAttributes, ContainerEnv: m.ContainerEnv, RemoteEnv: m.RemoteEnv,
		OnCreateCommand: cmdPtr(m.Lifecycle.OnCreate), UpdateContentCommand: cmdPtr(m.Lifecycle.UpdateContent),
		PostCreateCommand: cmdPtr(m.Lifecycle.PostCreate), PostStartCommand: cmdPtr(m.Lifecycle.PostStart),
		RemoteUser: m.RemoteUser, ContainerUser: m.ContainerUser, WorkspaceFolder: m.WorkspaceFolder,
		WorkspaceMount: m.WorkspaceMount, Privileged: m.Privileged, CapAdd: m.CapAdd, SecurityOpt: m.SecurityOpt,
		Init: m.Init, Customizations: m.Customizations,
	}
	for _, p := range m.ForwardPorts {
		g.ForwardPorts = append(g.ForwardPorts, p.Port)
	}
	for _, mt := range m.Mounts {
		g.Mounts = append(g.Mounts, mt.Raw)
	}
	g.RunArgs = append(append([]string{}, m.RunArgs...),
		"--cpus="+trimFloat(r.Resources.CPUs),
		fmt.Sprintf("--memory=%dm", r.Resources.MemoryMB),
	)
	return json.MarshalIndent(g, "", "  ")
}

// WriteGenerated writes the generated devcontainer.json into dir (mode 0600)
// and returns its path, ready for --config.
func (r Result) WriteGenerated(dir string) (string, error) {
	b, err := r.GeneratedDevcontainer()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "devcontainer.json")
	return p, os.WriteFile(p, b, 0o600)
}

// WriteSecretsFile writes the user's secrets as JSON for --secrets-file (mode 0600).
func (r Result) WriteSecretsFile(dir string) (string, error) {
	secrets := r.Secrets
	if secrets == nil {
		secrets = map[string]string{}
	}
	b, err := json.Marshal(secrets)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "secrets.json")
	return p, os.WriteFile(p, b, 0o600)
}

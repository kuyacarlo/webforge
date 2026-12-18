// Command forge-container is a thin wrapper around the upstream @devcontainers/cli.
// `resolve` merges webforge.yml + a repo's devcontainer.json into the generated
// config; up, build, read-configuration and exec pass that file to the CLI.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"webforge/internal/config"
	"webforge/internal/config/devcontainercli"
)

const usage = `usage: forge-container <command> [flags]

commands:
  resolve             merge webforge.yml + repo devcontainer.json, write the generated config
  up                  create or reuse the dev container
  build               build the dev container image
  read-configuration  print the CLI's view of the config
  exec                run a command in the dev container (after --)

run "forge-container <command> -h" for flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// multi collects a repeatable flag such as --id-label.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// cliFlags are the flags shared by the CLI subcommands.
type cliFlags struct {
	folder, config, dockerPath string
	labels                     multi
}

func (c *cliFlags) register(fs *flag.FlagSet, labels bool) {
	fs.StringVar(&c.folder, "workspace-folder", "", "workspace folder on the host (required)")
	fs.StringVar(&c.config, "config", "", "generated devcontainer.json from `forge-container resolve` (required)")
	fs.StringVar(&c.dockerPath, "docker-path", "", "podman or docker (default: podman if found)")
	if labels {
		fs.Var(&c.labels, "id-label", "name=value label to find the container (repeatable)")
	}
}

func (c *cliFlags) runner() (devcontainercli.Runner, error) {
	r, err := devcontainercli.Detect()
	if c.dockerPath != "" {
		r.DockerPath = c.dockerPath
		if len(r.Command) > 0 {
			err = nil
		}
	}
	return r, err
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("forge-container "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c cliFlags
	fail := func(err error) int {
		fmt.Fprintln(stderr, "forge-container:", err)
		return 1
	}

	switch args[0] {
	case "resolve":
		base := fs.String("base", "webforge.yml", "path to webforge.yml")
		repo := fs.String("repo", "", "repo checkout to read devcontainer.json from (optional)")
		size := fs.String("size", "", "machine size key from locked.resources.sizes (required)")
		out := fs.String("out", "", "directory to write devcontainer.json into (default: print it)")
		asJSON := fs.Bool("json", false, "print resolved fields and notes as JSON")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		return resolve(*base, *repo, *size, *out, *asJSON, stdout, stderr)

	case "up":
		c.register(fs, true)
		remove := fs.Bool("remove-existing-container", false, "remove the container first")
		secrets := fs.String("secrets-file", "", "JSON file of secret env vars")
		dotRepo := fs.String("dotfiles-repository", "", "dotfiles Git URL")
		dotInstall := fs.String("dotfiles-install-command", "", "dotfiles install command")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		r, err := c.runner()
		if err != nil {
			return fail(err)
		}
		res, err := r.Up(ctx, devcontainercli.UpOpts{WorkspaceFolder: c.folder, ConfigPath: c.config, IDLabels: c.labels,
			RemoveExisting: *remove, SecretsFile: *secrets, DotfilesRepo: *dotRepo, DotfilesInstall: *dotInstall}, stderr)
		if err != nil {
			return fail(err)
		}
		_ = json.NewEncoder(stdout).Encode(res)
		return 0

	case "build":
		c.register(fs, false)
		image := fs.String("image-name", "", "tag for the built image")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		r, err := c.runner()
		if err != nil {
			return fail(err)
		}
		if err := r.Build(ctx, devcontainercli.BuildOpts{WorkspaceFolder: c.folder, ConfigPath: c.config, ImageName: *image}, stderr); err != nil {
			return fail(err)
		}
		return 0

	case "read-configuration":
		c.register(fs, true)
		merged := fs.Bool("include-merged-configuration", false, "include the merged configuration")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		r, err := c.runner()
		if err != nil {
			return fail(err)
		}
		raw, err := r.ReadConfiguration(ctx, devcontainercli.ReadOpts{WorkspaceFolder: c.folder, ConfigPath: c.config, IDLabels: c.labels, IncludeMerged: *merged}, stderr)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, string(raw))
		return 0

	case "exec":
		c.register(fs, true)
		var env multi
		fs.Var(&env, "remote-env", "name=value for the command (repeatable)")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		r, err := c.runner()
		if err != nil {
			return fail(err)
		}
		code, err := r.Exec(ctx, devcontainercli.ExecOpts{WorkspaceFolder: c.folder, ConfigPath: c.config, IDLabels: c.labels, RemoteEnv: env, Cmd: fs.Args()}, stdout)
		if err != nil {
			return fail(err)
		}
		return code

	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "forge-container: unknown command %q\n\n%s", args[0], usage)
	return 2
}

// resolve prints the layered result and writes or prints the generated config.
func resolve(basePath, repo, size, outDir string, asJSON bool, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, "forge-container:", err)
		return 1
	}
	yml, err := os.ReadFile(basePath)
	if err != nil {
		return fail(err)
	}
	base, err := config.ParseBase(yml)
	if err != nil {
		return fail(err)
	}
	in := config.Input{Base: base, MachineSize: size}
	if repo != "" {
		in.Devcontainer, in.DevcontainerPath, err = config.FindDevcontainer(func(p string) ([]byte, error) {
			return os.ReadFile(filepath.Join(repo, p))
		})
		if err != nil {
			return fail(err)
		}
	}
	res, err := config.Resolve(in)
	if err != nil {
		return fail(err)
	}

	// Report: JSON for tools, aligned text for people. Both go to stderr when the config is printed.
	report := stdout
	if outDir == "" {
		report = stderr
	}
	if asJSON {
		_ = json.NewEncoder(report).Encode(struct {
			Fields any      `json:"fields"`
			Notes  []string `json:"notes"`
		}{res.Fields, res.Notes})
	} else {
		for _, f := range res.Fields {
			line := fmt.Sprintf("%-9s %-21s %s", f.Layer, f.Path, f.Value)
			if f.Note != "" {
				line += "  # " + f.Note
			}
			fmt.Fprintln(report, line)
		}
		for _, n := range res.Notes {
			fmt.Fprintln(report, "note:", n)
		}
	}

	if outDir == "" {
		gen, err := res.GeneratedDevcontainer()
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, string(gen))
		return 0
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return fail(err)
	}
	p, err := res.WriteGenerated(outDir)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, "wrote", p)
	return 0
}

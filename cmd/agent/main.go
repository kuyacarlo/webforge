// Command webforge-agent runs inside every workspace container and posts a
// heartbeat (editor clients, terminal input, ports, hook status) to the API.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"webforge/internal/agent"
)

func main() {
	printOnly := flag.Bool("print", false, "print one heartbeat as JSON and exit (no API call)")
	flag.Parse()

	// -print is a debugging aid that works without API settings.
	if *printOnly {
		cfg, _ := agent.ConfigFromEnv(os.Getenv)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(agent.NewCollector(cfg).Collect(time.Now()))
		return
	}

	cfg, err := agent.ConfigFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "webforge-agent:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("webforge-agent started", "workspace", cfg.WorkspaceID, "api", cfg.APIURL, "every", cfg.Interval)
	agent.Run(ctx, cfg)
}

// Command webforge is the WebForge control plane: dashboard, JSON API, agent
// endpoint and workspace proxy in one binary. Configuration comes from the
// environment (see internal/appconfig and deploy/webforge.env.example).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, nil); err != nil {
		slog.Error("webforge stopped", "err", err)
		os.Exit(1)
	}
}

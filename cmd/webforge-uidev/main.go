// Command webforge-uidev serves the dashboard UI with in-memory data and fake
// back ends so every screen is clickable without Postgres, Podman or OAuth.
// One user (kuya-carlo, instance admin) is signed in; /auth/logout signs out
// and any "Continue with" button signs back in.
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
)

func main() {
	addr := flag.String("addr", envOr("WEBFORGE_UI_LISTEN", "127.0.0.1:8090"), "listen address")
	basePath := flag.String("base-path", envOr("WEBFORGE_UI_BASE_PATH", "/app"), "dashboard URL path prefix")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("webforge-uidev listening", "url", "http://"+*addr+*basePath)
	if err := http.ListenAndServe(*addr, newServerAt(log, *basePath)); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

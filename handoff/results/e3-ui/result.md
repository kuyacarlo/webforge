# E3 — UI functional spot-checks via webforge-uidev (2026-12-18)

Target: `go run ./cmd/webforge-uidev` on 127.0.0.1:8090 (in-memory fakes).

Routes: /login 303→/ (uidev auto-session), / 200, /welcome 200, /new 200,
/w/9 + ?tab=config|ports|lifecycle|events 200, /w/11/build 200, /w/9/ide 200,
/settings 200 (dotfiles+defaults+secrets sections present), /admin 200,
/signed-out 200, unknown → 404.

Dashboard renders workspace rows with htmx filter tabs (all/running/stopped)
and search; config tab shows layer chips (platform/repo/user) — the core
config-layering idea is visible.

Not covered here: real-browser interaction checks (htmx swaps, SSE build log,
idle banner countdown) — those need Playwright; see handoff/40-E3-ui.md.

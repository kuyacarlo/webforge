# WebForge — agent rules

Self-hostable cloud dev environment for any Git host. `docs/HANDOFF.md` is the build spec. `design/screens/*.dc.html` is the look (source of truth for markup, copy, states). `design/screenshots/*.png` show each screen.

## Decisions (2026-11-24)

- App UI: **Go `html/template` + htmx**, served by the Go binary. No Next.js. Styling via **Tailwind** (standalone CLI through pnpm), theme from `design/design-system/tokens.json`.
- Module path `webforge`. Go 1.26. Postgres via `pgx/v5`, migrations with `goose` (embedded SQL in `migrations/`).
- Container engine: Docker Engine API Go SDK; must work on rootless Podman's socket (`unix:///run/user/$UID/podman/podman.sock`).
- License: MIT. `LICENSE` holds the MIT license text (decided 2026-12-25).

## Contracts

- `internal/core` holds domain types and interfaces (`Store`, `Engine`, `GitHost`, `Sessions`, `BuildLog`). Implement them; do not redefine them. If a contract must change, make it a separate commit titled `chore(core): ...` and explain why.
- Runtime dir contract: a host directory (`WEBFORGE_RUNTIME_DIR`) mounted read-only at `/opt/webforge` in every workspace. It contains `bin/webforge-agent`, `openvscode-server/`, and `bin/start` (starts agent + IDE). The engine lane mounts it; the agent lane owns its contents.

## Working rules

- State assumptions before building. TDD: failing test first. Prefer real end-to-end tests over mocks.
- pnpm only for JS. Podman is the owner's engine; never assume Docker-only behavior.
- Commits: signed (`git commit -S -s`), conventional prefix, one purpose per commit. Stage paths explicitly, never `git add .`/`-A`. Never `--no-verify`. Never push.
- Look before you delete or overwrite. Never `pkill -f` broad patterns.
- Frontend: no eyebrow/kicker labels, no ALL-CAPS labels, no text narrating the UI, no inline install commands, never the word "Codespaces" in copy, no invented numbers. Sizes in rem. Every visible control works.
- Comments: one short comment per functional block, no line-by-line narration.

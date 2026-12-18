# WebForge — shared context for all eval agents

Read this first. Every other file in `handoff/` assumes it.

## What WebForge is

Self-hostable cloud dev environment: sign in with a Git provider → pick a repo → workspace container built from `webforge.yml` + optional `devcontainer.json` → openvscode-server in the browser on its own subdomain → stop/start/rebuild/delete. Go binary (`cmd/webforge`) + in-workspace agent (`cmd/agent`) + `@devcontainers/cli` wrapper (`cmd/forge-container`). Postgres via pgx/goose. UI = Go templates + htmx + Tailwind. Engine = Docker API, must work on rootless Podman.

## Repo map (cwd = repo root)

- `internal/core` — frozen domain contracts (`ports.go`, `lifecycle.go`). Do not change without a separate `chore(core):` commit.
- `internal/{store,engine,config,workspace,proxy,idle,agent,agentapi,auth,provider,api,web,buildlog,appconfig,secretbox}` — implementation.
- `cmd/{webforge,agent,forge-container,webforge-uidev}` — binaries.
- `e2e/e2e_test.go` — the real Podman end-to-end suite (gated, see below).
- `deploy/` — install.sh, Caddyfile, compose.yaml, quadlets.
- `design/screens/*.dc.html` + `design/screenshots/*.png` + `design/design-system/tokens.json` — design source of truth.
- `web/` (app CSS via pnpm→`internal/web/static/`), `site/` (marketing, post-MVP).
- `runtime/`, `scripts/build-runtime.sh` — agent runtime dir contract.

## Ground rules for every agent

- `go test ./...` is currently green. Do not regress it.
- TDD: failing test first. Prefer real e2e over mocks.
- Commits: `git profile use <name>` first; `git commit -S -s`, conventional prefix, one purpose per commit, stage explicit paths, never `git add .`/`-A`, never `--no-verify`, **never push**.
- pnpm only for JS. Podman is the owner's engine — never assume Docker-only.
- Look before deleting/overwriting. No broad `pkill -f`.
- Frontend copy rules: never "Codespaces"; no eyebrow/kicker labels; no ALL-CAPS labels; no narrating copy; no inline install commands; sizes in rem; every visible control works.
- `internal/core` contracts: implement, don't redefine.
- Runtime dir contract: host dir mounted RO at `/opt/webforge` containing `bin/webforge-agent`, `openvscode-server/`, `bin/start`.

## Scale model (the requirement being tested)

"Thousands of users" = three numbers: **1,000+ registered**, **200 concurrent active sessions**, **~10–20 concurrent running workspaces** on the test rig. Idle auto-stop is the capacity lever (`idleTimeout` in `webforge.yml`).

**Test rig:** andromeda — i5-7500T 4c, 31 GiB RAM, Fedora 43 Server, rootless Podman. Reach by name `andromeda` / `andromeda.netbird.cloud`, never IP. Re-probe before operational action.

## E2E prerequisites (any agent needing live infra)

```bash
scripts/test-db.sh   # prints a DSN; export as WEBFORGE_TEST_DATABASE_URL
export DOCKER_HOST=unix:///run/user/$UID/podman/podman.sock
# @devcontainers/cli must be on PATH
```

The e2e suite: `WEBFORGE_E2E=1 WEBFORGE_TEST_DATABASE_URL=... go test -count=1 -timeout 60m -v ./e2e/`

## Reporting contract

Every agent ends with a report block:

```
## Report — <part>
- Evals run: <ids> — PASS/FAIL each with one-line evidence
- New artifacts: <files written>
- Bugs found: <id, severity, repro>
- Unverified: <what you could not run and why>
- Commits: <hashes>
```

Write raw logs under `handoff/results/<part>/` (gitignored or committed? — ask; default: commit small logs, keep big ones local and note the path).

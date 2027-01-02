# WebForge MVP Handoff

**Project**: WebForge — self-hostable cloud development environment for any Git host
**Status**: PoC is feature-complete on paper. `go test ./...` green (2026-12-18). The Podman e2e suite exists but has not been confirmed green recently — "works" means "needs eval" until E2E-1 passes.
**Last updated**: 2026-12-18 (rev 2 — incorporates mentor critique: scale model, PERF-6..10, design-conformance evals, Done-When fixes)
**Spec of record**: `docs/HANDOFF.md` (behavior/architecture) + `design/screens/*.dc.html` (look). This file is the *current-state* handoff; where they disagree on what exists, this file wins.

---

## Mission

Sign in with a Git provider → pick a repo → workspace built from `webforge.yml` + optional `devcontainer.json` → openvscode-server in the browser on its own subdomain → stop, start, rebuild, delete. Self-hosted on one Linux box, Docker Engine or rootless Podman.

---

## Scale model (the mentor's requirement, made testable)

"Thousands of users" decomposes into three different problems. MVP targets **one host**; the numbers below are the contract.

| Metric | MVP target | Why |
|--------|-----------|-----|
| Registered users | 1,000+ | Postgres + dashboard only; cheap |
| Concurrent active sessions | 200 | Proxy, WebSocket fan-out, SSE, pgx pool — measurable without containers |
| Concurrent running workspaces | **~10–20 on andromeda** | Each is a container + openvscode-server; this is the real ceiling |

**The idle-ratio model:** `running ≈ active × (session length / (session length + idleTimeout))`. With a 30m idle timeout and typical 1–2h sessions, thousands of registered users produce tens of running workspaces, not thousands. Idle auto-stop (`internal/idle`) is the biggest capacity lever we have — shorter timeout = more capacity, worse UX. The tradeoff is a config knob (`idleTimeout` in `webforge.yml`), and the default is recorded in `deploy/webforge.example.yml`.

**Single-host decision (made):** MVP = one host with a *measured, published* capacity (PERF-10). Multi-host is a post-MVP worker-node design — control plane + N engine agents. `internal/core/ports.go` interfaces (`Engine`, `Store`) are the seams that would carry it; the agent protocol (`POST /agent/heartbeat`, per-workspace token) is the existing remote-workspace precedent.

**Test rig:** andromeda — Lenovo 10YCS00P00, i5-7500T 4c, 31 GiB RAM, Fedora 43 Server, rootless Podman. All PERF numbers are measured there.

**Rootless Podman cliffs to measure (PERF-10 logs which trips first):**
- `fs.inotify.max_user_instances` / `max_user_watches` — shared across ALL workspaces under one UID; openvscode-server is file-watcher heavy. Likely first wall.
- `fs.file-max`, `kernel.pid_max`, `user.max_*` cgroup limits.
- Per-workspace network creation cost; disk quota enforcement depends on filesystem (XFS project quotas vs overlay) — verify, don't assume.
- Build storms: concurrent `@devcontainers/cli` builds are CPU/disk heavy; the build queue must protect running IDEs and the layer cache must survive.

---

## MVP Definition — Done When

Functional slice:
- [ ] Fresh Linux box: `sh deploy/install.sh` → signed-in dashboard in under 15 minutes (DEP-5) — dry-run verified 2026-12-18, real install pending
- [x] Repo with no `devcontainer.json` opens in browser IDE on the base image — `webforge/base:bookworm` built; e2e check PASS
- [x] Repo with `devcontainer.json` (image + 2 features + `postCreateCommand` + `forwardPorts`) builds correctly; Config tab shows the right layer for every field — e2e check PASS
- [x] Repo asking for more CPU than the locked size is capped; the build log says why — e2e check PASS
- [x] Port 3000 reachable at its subdomain for the owner; 403/redirect for anyone else — e2e check PASS
- [x] Idle workspace stops on its own; the volume survives stop and start — e2e check PASS
- [x] Podman e2e suite green (`WEBFORGE_E2E=1`, 5/5 in 274s, 2026-12-18); Docker parity **only if E2E-2 is green** — otherwise the claim is cut

Scale (new — the mentor's requirement):
- [x] PERF-6: 200 concurrent proxied WebSocket/HTTP sessions, no drops, per-conn cost recorded — `cmd/webforge-load`, 0 failures, p95 2.1ms (handoff/results/e2-scale/)
- [ ] PERF-7: 200 simultaneous OAuth sign-ins, no 5xx, no duplicate users — needs live dashboard+DB harness
- [ ] PERF-8: 50 concurrent workspace creates queue fairly, no starvation — needs live engine
- [ ] PERF-10: real containers ramped to failure on andromeda; ceiling + first-breaking limit published

Security (launch gates, not optional):
- [x] SEC-1..8 all pass — coverage map in handoff/results/e4-security/ (SEC-3 rests on design+unit, no dedicated two-tenant live probe)
- [ ] DEP-1..6 all pass — install.sh --dry-run verified; live install pending
- [x] SEC-9 under-load auth — 1300 unauthenticated probes during PERF-6 load, 0 bypasses

Quality:
- [x] `go test ./...` passes
- [x] DSN-V1..V5 copy-rule greps clean; DSN-S1 coverage manifest complete (every canvas mapped or tagged out-of-MVP) — harness `tests/design/conformance.mjs` + manifest.json: all V rules PASS (V5 whitelists selfhost install page), 36/36 canvases mapped, 13 uidev routes DOM-checked

---

## What Exists Today (verified against the tree)

### Control plane — `cmd/webforge/`
- Single Go binary: HTTP API + HTML UI + workspace proxy + agent endpoint.
- Graceful shutdown, `/healthz`, env-driven config (`appconfig`), embedded default `webforge.yml`.
- `cmd/webforge-uidev/` — the whole dashboard with in-memory fakes; the target for all UI/DSN evals.
- `cmd/forge-container/` — thin wrapper over `@devcontainers/cli` (`resolve`, `up`, `build`, `read-configuration`, `exec`). The riskiest spike; exists and has tests.

### Domain core — `internal/core/`
- Workspace state machine + legal-transition table, provider kinds, visibility, build steps, domain structs, `ports.go` interfaces (the multi-host seams).

### Persistence — `internal/store/` + `migrations/`
- pgx/v5 Postgres store, goose migrations. AES-GCM sealed secrets (`internal/secretbox`), OAuth token lifecycle, `memstore` for tests.

### Config layering — `internal/config/`
- `webforge.yml` + `devcontainer.json` merge with per-field layer tracking. Heavily table-tested — the best-tested code in the repo and the core product idea.

### Engine — `internal/engine/`
- Docker Engine API via moby client; rootless Podman socket. Per-workspace network, volumes, cgroup quotas, non-root `dev`, no `--privileged`, gVisor toggle.

### Auth — `internal/auth/`, `internal/provider/`
- OAuth2 for GitHub, GitLab, Forgejo, Gitea (env-seeded, first user = admin). Repo listing, clone tokens. `CloneToken` returns the OAuth token for all kinds today (GitHub App tokens are post-MVP).

### Workspace lifecycle — `internal/workspace/`
- Create → build → start → stop → rebuild → delete via the state machine. Build pipeline: clone (depth 1, scoped token) → resolve → `forge-container` → features → IDE+agent inject → hooks → dotfiles → ready. SSE streaming via `internal/api/workspaces/stream.go` + `internal/buildlog/`.

### Agent — `cmd/agent/`, `internal/agent/`, `internal/agentapi/`
- Heartbeat, port discovery, idle helpers, lifecycle hooks. Runtime contract in `runtime/` + `scripts/build-runtime.sh`.

### Proxy — `internal/proxy/`
- Host routing (`<ws>.ws.<domain>`, `<port>-<ws>.ws.<domain>`), visibility enforcement, cookie isolation, WebSocket pass-through.

### Idle — `internal/idle/`
- Activity → auto-stop; keep-alive; tested.

### UI — `internal/web/`
- Go templates + htmx + SSE; Tailwind via pnpm → `internal/web/static/app.css`.
- Routes: `/login`, `/signed-out`, `/`, `/welcome`, `/new` (+resolve/repos), `/w/:id`, `/w/:id/build`, `/w/:id/ide`, `/w/:id/idle`, keep-alive, port visibility, `/settings`, `/admin`.

### Deploy — `deploy/`
- `install.sh` (idempotent, `--dry-run`, quadlet|compose), `Caddyfile` (wildcard DNS-01 block documented but commented pending DNS plugin), `compose.yaml`, quadlets, env examples. `deploy_test.go` guards assets.

### Marketing site — `site/`
- Static Tailwind pages → `site/dist/`. **Post-MVP until E2E-1 is green** — and DSN-V8 means no capacity claims until PERF-10 publishes numbers.

### Tests
- ~200 `func Test` across 34 files; `go test ./...` all green.
- `e2e/e2e_test.go`: fake GitHub + real git smart-HTTP + real `@devcontainers/cli` builds on rootless Podman, driving the real binary. Gated behind `WEBFORGE_E2E=1`. `e2e/prebuild_test.go` covers the prebuild hit path PB-1..6 on the same harness (`e2e/env_test.go`).

---

## Known Gaps / Unverified

| Area | State | Risk |
|------|-------|------|
| Full e2e on live Podman | **Green** — `TestPodmanEndToEnd` 5/5 (2026-12-25, 312s); prebuild suite PB-1..6 6/6 (57s) | Low — rerun on changes |
| `webforge/base:bookworm` image | **Built** (`images/base/Containerfile`); install.sh builds it when missing | Low |
| Scale: concurrency evidence | PERF-6 + SEC-9 done via `cmd/webforge-load` (200 sessions, 0 fail); PERF-7/8/9/10 pending live install | Medium |
| Prebuilds / cold start | **PB-A + image GC + PB-1..6 e2e implemented** (2026-12-25): content-addressed `prebuild-<sha>` tags shared across workspaces, singleflight, rebuild=force, daily `internal/imagegc` pass, prebuild-hit e2e green on rootless Podman (`handoff/results/e9-prebuilds/result.md`). Remaining: refresher (PB-C), PB-7 cold-start delta on andromeda | Low |
| Email verification (`/verify`) | Not in code; spec says unverified can't create workspaces | Medium — decide now (see below) |
| Docker Engine parity | Code supports it; e2e is Podman-only | Medium — cut claim unless E2E-2 green |
| Wildcard TLS DNS-01 | Caddyfile block commented pending DNS plugin build | Medium |
| Team/Billing/License/API keys/Notifications/Delete/Ops screens | Not implemented | Out of MVP scope; **License screen is a revenue dependency if self-hosted licensing is the business model — decide** |
| WebForge Cloud | Spec mentions it; conflicts with "runs without me" | **Post-MVP, conditional** — see Business note |
| License | MIT chosen 2026-12-25; `LICENSE` and site copy updated | Closed |

**Email verification decision (make it now):** with provider-only signup, the Git provider has already verified the email. Descope `/verify` for MVP and record that assumption; revisit if a provider without verified email is added.

**Business note:** "runs without me" + self-hosted-first ⇒ sell/support the self-hosted product first. Cloud (hosted fleet, abuse surface, billing, on-call) is post-MVP and conditional. If licensing is the revenue path, the License screen moves from non-goal to launch dependency — decide before publishing `site/`.

---

## Critical Path (ordered)

1. ~~E2E-1 on Podman~~ — **done, 5/5 green.**
2. ~~Build `webforge/base:bookworm`~~ — **done.**
3. ~~Stub-agent load harness~~ — **done** (`cmd/webforge-load`); PERF-7/8/9 still need the live dashboard.
4. **PERF-10 on andromeda** — ramp real workspaces to failure; publish ceiling + first-breaking limit.
5. **Sysctls in `install.sh`** — raise/document inotify etc. per PERF-10 findings; rerun.
6. **Real GitHub OAuth smoke (MAN-1)** — scheduled, not optional.
7. **Deploy evals DEP-1..6**, then finish **SEC live checks** (SEC-3 two-tenant probe).
8. ~~**E9 prebuilds PB-A + image GC + e2e PB-1..6**~~ — **done** (`handoff/95-E9-prebuilds.md`, `handoff/results/e9-prebuilds/result.md`). Remaining: PB-C refresher, PB-7 cold-start delta on andromeda.
9. **DSN evals** — V1..5 greps first (cheap), then S1/S2 manifest, then screen diffs.
10. Post-MVP: worker-node design doc, Cloud decision, License screen if revenue path.

---

## Environment

- Postgres 15+ (`scripts/test-db.sh` spins a throwaway one on Podman)
- Docker Engine **or** rootless Podman (`unix:///run/user/$UID/podman/podman.sock`)
- `@devcontainers/cli` on PATH for `forge-container`
- DNS: public site at `webforge.<domain>/`, dashboard at `webforge.<domain>/app`, and `*.ws.<domain>` → server; Caddy DNS-01 for the wildcard
- Env: `deploy/webforge.env.example`

---

## Evals

Run in order. **[live]** = Postgres+Podman+`@devcontainers/cli`; **[manual]** = browser; **[unit]** = nothing.

### E0 — Static / unit

| ID | Eval | Command | Pass |
|----|------|---------|------|
| E0-1 | Compiles | `go build ./...` | exit 0 |
| E0-2 | Unit suite | `go test ./...` | all ok |
| E0-3 | Vet | `go vet ./...` | clean |
| E0-4 | App CSS build | `cd web && pnpm install && pnpm build` | `internal/web/static/app.css` regenerated |
| E0-5 | Site build | `cd site && pnpm install && pnpm build` | `site/dist/` populated |
| E0-6 | Runtime dir | `scripts/build-runtime.sh /tmp/wf-runtime` | `bin/webforge-agent`, `bin/start`, `openvscode-server/` present |
| E0-7 | Migrations/store | `WEBFORGE_TEST_DATABASE_URL=... go test ./migrations/ ./internal/store/` | ok |
| E0-8 | Config merge truth table | `go test ./internal/config/ -v` | all cases: layers, caps, feature/port merge |
| E0-9 | State machine | `go test ./internal/core/ -run Lifecycle -v` | illegal transitions rejected |
| E0-10 | Sealed secrets | `go test ./internal/secretbox/ -v` | round-trip ok; ciphertext ≠ plaintext |

### E1 — Podman end-to-end **[live]**

Prereqs: `scripts/test-db.sh` → export `WEBFORGE_TEST_DATABASE_URL`; `DOCKER_HOST=unix:///run/user/$UID/podman/podman.sock`; `@devcontainers/cli` installed.

| ID | Eval | What it proves |
|----|------|----------------|
| E2E-1 | `WEBFORGE_E2E=1 go test -count=1 -timeout 60m -v ./e2e/` | Full slice on rootless Podman: OAuth ×2 users, parallel builds, base + devcontainer repos, CPU cap + log note, port owner-only, idle stop, volume survives, delete cleans everything |
| E2E-2 | Same suite on Docker Engine | Parity — **run it or cut the claim** |
| E2E-3 | Cancel mid-build | `CancelBuild` lands in a legal state; retry works |
| E2E-4 | Build failure | Broken devcontainer.json → `failed`, step + log + events correct |
| E2E-5 | Rebuild after adding devcontainer.json | Plain repo picks up the file on rebuild |
| E2E-6 | Restart webforge mid-run | Workspaces resume; no orphaned `building` |
| E2E-7 | **Base-image run** | Same suite with `webforge/base:bookworm` (not the slim stand-in) once the image exists |

### E2 — Scale evals **[live]** — the mentor's requirement

Two harnesses: (a) stub-agent load tests for control-plane numbers, (b) real containers on andromeda for the true ceiling. Set N from the scale model; record RAM/CPU/latency per unit.

| ID | Eval | Method | Pass |
|----|------|--------|------|
| PERF-6 | 200 concurrent proxied sessions | k6 or Go harness → stub workspaces via proxy; mix HTTP + WS upgrade | No drops/timeouts at N=200; latency + RAM per conn recorded; `/healthz` stays fast |
| PERF-7 | 200 simultaneous OAuth sign-ins | Stub provider (`providertest.Fake` scaled up) | No 5xx; no duplicate users; pgx pool doesn't exhaust |
| PERF-8 | 50 concurrent workspace creates | API hammer with valid sessions | Queue bounded; per-user fairness (`maxPerUser`); no starvation; UI shows honest state |
| PERF-9 | 200 dashboards + SSE build streams | Open N `/` + N build SSEs | Postgres pool healthy; SSE fan-out doesn't pile up goroutines/FDs |
| PERF-10 | **Real containers ramp to failure on andromeda** | Create workspaces until something breaks; log which limit trips first (inotify? RAM? pid?) | Published ceiling + first-breaking resource; rerun after sysctl raises |
| PERF-11 | Idle-ratio validation | Measure actual running:registered ratio under synthetic load | Matches the model within tolerance; idle reaper is the lever |
| PERF-12 | Build storm protection | K concurrent builds while M IDEs are active | IDE latency unaffected beyond budget; layer cache survives; queue ordering sane |

### E3 — UI evals **[manual]** — `go run ./cmd/webforge-uidev`

| ID | Screen | Eval |
|----|--------|------|
| UI-1 | `/login` | One "Continue with" per configured provider, host shown; signed-out link works |
| UI-2 | `/` dashboard | Filter tabs recount; search; empty state "No workspaces in this view."; status = word + dot |
| UI-3 | `/welcome` | Repo filter; clone-URL field; Open → `/new` |
| UI-4 | `/new` | Repo/branch/machine re-calls `/new/resolve`; chips update; oversized machine disabled with reason |
| UI-5 | `/w/:id/build` | Step list + SSE log; Cancel works; "Open when ready" gated |
| UI-6 | `/w/:id` | All tabs; visibility select; Public disabled "+(admin disabled)"; fixed-height panels |
| UI-7 | `/w/:id/ide` | Loads via proxy; idle warning + Keep running actually works |
| UI-8 | `/settings` | Dotfiles/defaults save; secrets add/replace/delete; values never re-shown |
| UI-9 | `/admin` | Non-admin blocked; meters; webforge.yml validates; Force stop only on running |
| UI-10 | 404/500 | Templates render; 500 shows error ID, no stack |
| UI-11 | Phone width | Sidebar stacks, toolbars wrap, tables scroll at ~360px |
| UI-12 | Design-rule audit | No eyebrows/ALL-CAPS/"Codespaces"; rem not px; contrast ≥4.5:1; 44px targets |

### E4 — Security evals (launch gates)

| ID | Eval | Pass |
|----|------|------|
| SEC-1 | Cookie scope | Dashboard session cookie never on `*.ws.`; port cookie short-lived + host-scoped via redirect |
| SEC-2 | Port visibility | private/org/public enforced in proxy incl. WS upgrade; never in container |
| SEC-3 | Cross-workspace isolation | A can't reach B's ports/agent (separate networks) |
| SEC-4 | CSRF | All writes reject missing/bad `X-CSRF-Token` |
| SEC-5 | Secrets hygiene | AES-GCM; tokens never in logs/images/volumes; grep clean |
| SEC-6 | Caps | `runArgs`/`privileged`/`capAdd`/host mounts denied unless admin allows; `dev` user; cgroup limits = size |
| SEC-7 | Clone scoping | Depth-1 + scoped token; not baked into image/volume |
| SEC-8 | Host-header spoofing | `evil.example.com`, `foo.ws.other.com` can't route to a workspace |
| SEC-9 | Scale-security | PERF-6/7/8 runs produce no auth bypass under concurrency (re-run SEC-2/4 checks during load) |

### E5 — Deploy evals **[live]**

| ID | Eval | Pass |
|----|------|------|
| DEP-1 | `install.sh --dry-run` | Prints plan, changes nothing |
| DEP-2 | Real install on fresh box | `.env` + units written; secrets preserved on re-run; edited config never overwritten |
| DEP-3 | Services healthy | webforge + caddy + postgres up; `/healthz` 200 |
| DEP-4 | TLS | Valid certs on dashboard + `*.ws.` via DNS-01 |
| DEP-5 | Fresh-box clock | install.sh → signed-in dashboard < 15 min |
| DEP-6 | Upgrade | Re-run installer + compose upgrade; no data loss; migrations apply |
| DEP-7 | Sysctl guard | install.sh checks/raises inotify etc. per PERF-10 findings |

### E6 — Provider evals

| ID | Eval | Pass |
|----|------|------|
| PRV-1 | **Real GitHub OAuth** (MAN-1, scheduled) | Sign in, repo list, clone — the single manual gate |
| PRV-2 | Forgejo/Gitea self-hosted | `--provider-url` path works |
| PRV-3 | GitLab | Verify or descope |
| PRV-4 | Token refresh/expiry | Clean re-auth, no hung build |
| PRV-5 | Revoked access | Clear error state, not a hang |

### E7 — Design-conformance evals (built UI vs `design/screens/*.dc.html`)

Separate from UI-1..12: those test that controls *work*; these test that the result *looks and reads like the design*. Different failure modes, don't merge.

**Harness:** `go run ./cmd/webforge-uidev` + Playwright + `pixelmatch`. Frozen clock, animations off, local fonts, network blocked, viewports 360/768/1280/1920. Baselines = `design/screenshots/*.png` where they exist, else render of the `.dc.html`. Fixture data must match canvas content (`tests/design/manifest.json`). Mask dynamic regions with reasons. Firefox + WebKit too; IDE iframe out of pixel scope.

**DSN-T — tokens/pipeline:**
| ID | Eval | Pass |
|----|------|------|
| DSN-T1 | tokens.json valid | parses, no dupes/unresolved refs |
| DSN-T2/3 | Generated CSS current | re-run `tokens.mjs`/`pnpm build`, `git diff --exit-code` clean |
| DSN-T4 | No arbitrary Tailwind values for tokenized things | 0 |
| DSN-T5 | No raw hex/rgb outside tokens | 0 |
| DSN-T6 | Sizes in rem not px | 0 outside 1px borders |
| DSN-T7..10 | Semantic colors, type scale, spacing, radii render per token | computed styles equal |
| DSN-T11 | Mutation test | change one token → pixels change |
| DSN-T12 | Token contrast pairs | text ≥4.5:1, UI ≥3:1 |

**DSN-S — screen parity:**
| ID | Eval | Pass |
|----|------|------|
| DSN-S1 | Coverage manifest: all 37 canvases → route or tagged out-of-MVP with reason | 0 unmapped; prints "N of 37" |
| DSN-S2 | Every route has a canvas | 0 silent routes |
| DSN-S3..S13 | Pixel diff per implemented screen (login, dashboard, welcome, new+config panel, build, workspace each tab, IDE chrome, settings, admin, 404/500, signed-out) at 3 viewports | ≤ baseline (start 2%), Firefox/WebKit within budget |
| DSN-S14 | Layout landmarks ±4px | sidebar/header/main/panels |
| DSN-S15 | Static text parity | diff empty or whitelisted w/ reason |
| DSN-S16 | 360px layout | matches canvas or logged as design gap |
| DSN-S17 | Dark/light parity | if design has both |

**DSN-C — components:** inventory gallery (DSN-C1); status pill = word+dot everywhere (C2); config-layer chips unmistakable (C3); disabled machine sizes show reason (C4); log viewer spec (C5); admin meters (C6); no layout jump (C7); Public-disabled copy (C8); secrets masked (C9); one icon set (C10); favicon 16px (C11); empty states per copy (C12).

**DSN-M — state matrix:** all workspace states render per design (M1); htmx loading indicator (M2); designed 4xx/5xx (M3); failed-build highlight (M4); idle warning −5m (M5); quota/capacity reasons (M6); provider revoked re-auth (M7); 0/1/20/500 workspaces (M8); 120-char truncation (M9); non-admin /admin 403 (M10); SSE reconnect no dupes (M11).

**DSN-X — interaction:** hover/focus/active/disabled per canvas (X1); focus ring ≥3:1 (X2); keyboard walk (X3); htmx focus/scroll (X4); transitions + reduced-motion (X5); destructive confirms (X6); tab recounts (X7); CLS=0 (X8).

**DSN-V — copy/voice:** never "Codespaces" (V1); no eyebrows (V2); no ALL-CAPS incl. text-transform (V3); no narrating copy (V4); no inline install commands (V5); errors say what+next, 500 shows ID (V6); one glossary (V7); **site claims trace to PERF-10/DEP-5 numbers — 0 unsupported** (V8); no lorem/TODO/placeholder in shipped pages (V9); legal pages real + license-consistent (V10).

**DSN-A — a11y:** axe-core every route × viewports (A1); contrast ≥4.5:1 measured (A2); 44px targets at 360 (A3); 200%/400% zoom reflow (A4); SR names (A5); live regions for log/idle (A6); forced-colors usable (A7).

**DSN-P/B — perf-as-design + browsers:** asset budget, zero external requests, first-paint budget, htmx payload budget, site og:image (P1..5); Chromium/Firefox/WebKit parity + min-browser doc + IDE iframe WS in all three (B1..3).

**DSN run order:** T1..3 → S1/S2 (size the gap) → V1..5 (cheap greps, hard rules) → S3..S13 → M → A → rest.

---

## Design Source of Truth

- `design/screens/*.dc.html` — 37 canvases; MVP app set per `docs/HANDOFF.md`.
- `design/design-system/tokens.json` + `web/scripts/tokens.mjs` — tokens → Tailwind.
- `design/screenshots/*.png` — pixel baselines for DSN evals.
- Copy rules: never "Codespaces"; no eyebrow/ALL-CAPS/narrating/inline-install; rem not px.

---

## Working Rules (from AGENTS.md)

- `internal/core` contracts frozen; changes need separate `chore(core):` commit with rationale.
- Runtime dir contract: host dir RO at `/opt/webforge` (`bin/webforge-agent`, `openvscode-server/`, `bin/start`).
- TDD: failing test first; prefer real e2e over mocks.
- Commits: `git commit -S -s`, conventional prefix, one purpose, explicit paths, never `--no-verify`, never push.
- pnpm only for JS. Podman is the owner's engine — never assume Docker-only.
- Look before deleting; no broad `pkill -f`.

---

*Rev 2 incorporates the mentor critique: scale is now a defined model with measurable evals (PERF-6..12), security/deploy evals are Done-When gates, Docker parity is conditional on E2E-2, the base image is critical-path, Cloud is post-MVP, and the full design-conformance suite (DSN-*) is specced. Remaining unknowns: whether e2e passes today, real RAM per idle workspace, and whether disk quotas enforce on the target filesystem.*

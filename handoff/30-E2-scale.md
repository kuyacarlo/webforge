# Part E2 — scale evals (the mentor's requirement)

Read `handoff/00-CONTEXT.md` first. Depends on E1 being green (you need a working system to load). Run on **andromeda** for anything touching real containers.

## Scope

Two harnesses:
- **Control-plane load** (no real containers): stub workspaces/agent, drive proxy + API + SSE + OAuth with k6 or a Go harness. Targets: 200 concurrent sessions, 200 sign-ins, 50 creates, 200 dashboards+SSE.
- **Real-container ramp**: create real workspaces on andromeda until failure; record the ceiling and the first resource that breaks.

## Evals

| ID | Eval | Method | Pass |
|----|------|--------|------|
| PERF-6 | 200 concurrent proxied sessions | Stub workspaces behind the proxy; mix HTTP + WS upgrade | No drops/timeouts at N=200; latency + RAM/conn recorded; `/healthz` fast throughout |
| PERF-7 | 200 simultaneous OAuth sign-ins | Scale `providertest.Fake` or run N parallel callback flows | No 5xx; no duplicate users; pgx pool doesn't exhaust |
| PERF-8 | 50 concurrent workspace creates | Valid sessions POST `/api/workspaces` | Bounded queue; `maxPerUser` fairness; no starvation; UI state honest |
| PERF-9 | 200 dashboards + SSE build streams | N `GET /` + N open build SSEs | Pool healthy; no goroutine/FD leak; SSE fan-out sane |
| PERF-10 | Ramp real workspaces to failure | Create workspaces until break | **Publish ceiling + first-breaking limit** (watch `fs.inotify.max_user_instances`, `max_user_watches`, `fs.file-max`, `kernel.pid_max`, RAM, disk quota enforcement) |
| PERF-11 | Idle-ratio validation | Synthetic load; measure running:registered | Matches `running ≈ active × session/(session+idleTimeout)` within tolerance |
| PERF-12 | Build storm | K concurrent builds + M active IDEs | IDE latency within budget; layer cache survives; queue protects IDEs |

## Build notes

- Prefer a Go harness in `e2e/` or `internal/` reusing `providertest.Fake` and the e2e `harness` client patterns over adding k6 (keeps it in-repo, testable).
- Stub workspaces: you need rows in `running` state pointing at something the proxy will forward to — a tiny HTTP+WS echo server per fake workspace is enough; do NOT need real containers for PERF-6/7/8/9.
- PERF-10 is the expensive one: start at the model's ~10–20 and ramp; log `podman stats`, sysctl values before/after.
- Record everything under `handoff/results/e2-scale/` (numbers tables + raw logs).

## Constraints

- Don't weaken quotas or security to hit numbers — the point is finding real ceilings.
- If PERF-10 breaks on inotify/pids, that's a *finding*, not a failure — document it, then the fix is a sysctl in `install.sh` (coordinate with the deploy part; don't both edit it).
- Watch disk: each real workspace is GBs; clean up aggressively between ramp steps.

## Report

Standard block + a **capacity table**: metric, achieved N, first failure, limiting resource. This feeds site copy (DSN-V8) — numbers must be real.

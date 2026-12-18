# WebForge MVP — eval agent dispatch board

Source of truth: `../MVP-HANDOFF.md` (rev 2). Shared context every agent reads first: `00-CONTEXT.md`.

## Parts

| Part | File | Needs live infra? | Depends on | Blocks |
|------|------|-------------------|------------|--------|
| E0 unit/static | `10-E0-unit.md` | no | — | everything (gate) |
| E8 gaps (base image, verify decision) | `90-E8-gaps.md` | partial | — | E1-E2E-7, Done-When |
| E1 Podman e2e | `20-E1-e2e.md` | **yes** | E0 green | E2, E4-live, E5 |
| E2 scale | `30-E2-scale.md` | **yes** (andromeda) | E1 green | Done-When scale, DSN-V8, DEP-7 |
| E3 UI functional | `40-E3-ui.md` | no (uidev) | — | E7 harness reuse |
| E4 security | `50-E4-security.md` | partial | E1 for live checks; E2 for SEC-9 | MVP launch |
| E5 deploy | `60-E5-deploy.md` | **yes** (fresh box/andromeda) | E1; DEP-7 needs E2 | MVP launch |
| E6 providers | `70-E6-providers.md` | partial | owner OAuth creds for PRV-1 | "any Git host" claim |
| E7 design conformance | `80-E7-design.md` | no (uidev + Playwright) | E3 run first | DSN-S1 "N of 37" |
| E9 prebuilds | `95-E9-prebuilds.md` | partial | E1 green; E0 for seam change | cold-start parity, image GC |

## Dispatch order

**Wave 1 (parallel, no conflicts):**
- E0 — gate; everything waits on it
- E8 — base image recipe unblocks E2E-7
- E3 — uidev only, zero infra
- E7 harness build can start (T1–T6 greps need no uidev)

**Wave 2 (after E0+E1 green):**
- E1 on andromeda (longest pole — real builds)
- E4 unit-mappable checks can start anytime; live checks wait for E1

**Wave 3 (after E1):**
- E2 scale harness + PERF-6..9 (control plane) — can start before PERF-10
- E5 deploy on andromeda
- E6 PRV-2/3/4/5 (fake/self-hosted); PRV-1 needs owner

**Wave 4:**
- E2 PERF-10 real ramp (needs E8's base image for realistic numbers)
- E7 screen diffs (needs E3 evidence + manifest)
- E4 SEC-9 under-load (needs E2 harness)
- DEP-7 sysctls (needs PERF-10 findings)
- E9 prebuilds (needs E1 green for e2e coverage; PB-A can start on unit/integration tests earlier)

## Conflict map (don't double-assign)

- `deploy/install.sh` — E5 owns; E2 only *recommends* sysctl changes via report
- `e2e/e2e_test.go` — E1 owns; E2 reuses its harness patterns, extends in new files
- `tests/design/` — E7 owns
- `internal/web/templates` + `internal/web/static` — E3 fixes small, E7 reports diffs; E7 does NOT fix, E3 does NOT pixel-diff
- `internal/core` — nobody touches; violations → `chore(core):` commit + report
- `internal/workspace/build.go`, `cmd/webforge/adapters.go` — E9 owns; E1 only extends e2e coverage

## Reporting

Each agent writes its report block (see 00-CONTEXT) + raw artifacts under `handoff/results/<part>/`. The dispatcher collects reports and updates `../MVP-HANDOFF.md` checkboxes.

# E9 — prebuilds (PB-1..6 e2e)

Date: 2026-12-25. Host: 8 CPU / 11.7 GiB, rootless Podman (socket `unix:///run/user/1000/podman/podman.sock`),
throwaway Postgres from `scripts/test-db.sh` (`127.0.0.1:55432`), `@devcontainers/cli 0.93.0` via `pnpm dlx`.

Command (targeted prebuild suite, `e2e/prebuild_test.go`):

```
WEBFORGE_E2E=1 WEBFORGE_TEST_DATABASE_URL=postgres://webforge:…@127.0.0.1:55432/webforge?sslmode=disable \
  DOCKER_HOST=unix:///run/user/1000/podman/podman.sock \
  go test -count=1 -timeout 30m -v -run TestPrebuildE2E ./e2e/
```

Result: **PASS — PB-1..6 / 6 green** in 56.76s (the previous run of the same file was the PB-4 red check: concurrent singleflight waiters logged neither build nor reuse).

Regression on the existing suite (`-run TestPodmanEndToEnd`, same env): **PASS — 5/5** in 311.88s.

| ID | Eval | Result |
|----|------|--------|
| PB-1 | Second workspace, same repo+config | **PASS** — ws B shares ws A's `localhost/<prefix>prebuild-<key>` tag and container image ID, B's build log shows `using prebuild <key[:12]>` with no `@devcontainers/cli` output and `build image` → `install features` in ≤2s; postCreate ran and the repo is present on the hit |
| PB-2 | Config change misses | **PASS** — branch `alt` (different `containerEnv`) builds its own prebuild tag, runs the CLI, gets `APP_RELEASE=v2`; ws A stays `running` on its own image with `APP_RELEASE=v1` |
| PB-3 | User-layer change misses | **PASS** — hubot's saved default size `medium` resolves to a different generated config (runArgs) → new prebuild tag, hubot gets 2 CPUs / 1536 MiB, owner's small workspace stays at 1 CPU; no secrets cross users |
| PB-4 | Concurrent creates, same key | **PASS** — 5 simultaneous creates of `acme/storm`: exactly one build log has CLI output, four show prebuild reuse, all five run the same image ID |
| PB-5 | Secrets never in prebuild | **PASS** — owner/hubot secrets configured before the builds; `podman image inspect` + `podman history --no-trunc` of every prebuild tag contain neither secret; runtime env injection still present on build and hit containers |
| PB-6 | GC | **PASS** — after deleting the alt workspace and tagging an orphan `ws-999999`, `imagegc.Run` (Now shifted +48h so every image is past MinAge) removes the stale prebuild tag and the orphan `ws-*` tag, keeps all in-use prebuild tags and the base image |
| PB-7 | Cold-start delta | **Not verified** — needs the andromeda-class box measurement; e2e proves the step is skipped, not the wall-clock delta |
| PB-8 | Refresh (PB-C only) | Not in scope — background refresher not built |

Changes that made the evals pass:

- `e2e/prebuild_test.go`: PB-1..6 coverage beside the existing suite; `e2e/env_test.go`:
  shared `newE2E` boot helper (fake Git host, schema, runtime dir, binary) reused by
  `TestPodmanEndToEnd`, plus DB accessors for a build's `built_image` and log file.
- `internal/workspace/build.go`: `builtImage` now logs `using prebuild <key>` for every
  caller that did not run the CLI itself, including singleflight waiters — previously a
  workspace that joined an in-flight build logged neither a build nor a reuse reason
  (the PB-4 red check). `internal/workspace/service_test.go` asserts the same.
- `e2e/e2e_test.go`: plain-workspace image assertion moved from the retired `ws-<id>`
  tag to `prebuild-<key>` (PB-A changed the tag scheme).

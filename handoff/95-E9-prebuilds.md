# Part E9 — prebuilds (Codespaces-parity cold start)

> **Status 2026-12-25:** PB-A implemented (`internal/workspace` `builtImage`/`prebuildKey`, `runnerAdapter.PrebuildTag`, `engine.ImageExists`), image GC implemented (`internal/imagegc`, daily pass in `server.go`, PB-6), and the prebuild-hit e2e suite covers PB-1..6 (`e2e/prebuild_test.go`, results in `results/e9-prebuilds/result.md`, last run 6/6 green). Remaining: PB-7 cold-start measurement on andromeda, PB-C background refresher (PB-8).

Read `handoff/00-CONTEXT.md` first. This is a **feature build**, not just an eval — it closes the biggest gap vs hosted dev environments: every workspace create currently pays clone + `devcontainer build`.

## Why it's tractable here

The built image contains **only** base image + features + lifecycle-free config — the repo lives on the workspace volume and `postCreateCommand` runs inside the running container (`internal/workspace/build.go` `runHook`), not in the image. So the image is a pure function of:

```
prebuild key = sha256( resolved DevcontainerJSON || res.Image || feature versions )
```

Same repo + same branch + same platform/user config layers → same image, reusable across **all users and all workspaces**. No repo SHA in the key, no per-user inputs (secrets are injected at runtime, never baked — SEC-5/7 already guarantee this).

## Current state (verified)

- `cmd/webforge/adapters.go` `runnerAdapter.Build`: writes generated devcontainer.json to a temp dir, calls `@devcontainers/cli build` with `ImageName: localhost/<prefix>ws-<workspaceID>:latest`. The tag is decided here — it is the seam.
- `internal/workspace/build.go`: `build()` always runs clone → resolve → `Runner.Build` → `up`. `cfg.BuiltImage` is stored per workspace.
- No image GC exists; every workspace leaves a `ws-<id>:latest` image behind.

## Design

### Tag scheme

`localhost/webforge-prebuild/<key[:16]>:latest` — content-addressed, shared. Keep `ws-<id>` tags only as a fallback path or drop them entirely (prefer drop: one less image per workspace).

### Build flow change (`internal/workspace/build.go`)

After `resolve config` (you need `res.DevcontainerJSON` + `res.Image` for the key — clone can even move *after* the image step since the image doesn't contain the repo):

1. Compute key, check `Engine.ImageExists(ctx, tag)` (new narrow interface method or a `Has` on the runner — do NOT put podman specifics in `internal/workspace`; add to the `Runner`/engine seam).
2. **Hit**: skip `Runner.Build`, log `using prebuild <key>`, set `cfg.BuiltImage = tag`. Still clone + hooks + dotfiles.
3. **Miss**: build to the prebuild tag (not `ws-<id>`), set `cfg.BuiltImage`.

Note ordering: today clone happens before resolve because `resolve()` reads devcontainer.json **from the Git host API**, not the clone — verify; if resolve is API-based, reorder to resolve → prebuild-check → clone → up, saving clone time on hits too. If resolve needs the clone, keep order and accept it.

### Refresh policy (the "prebuild" part proper)

Codespaces rebuilds on push. Offline/self-hosted equivalent, in increasing effort:

- **PB-A (MVP)**: lazy — first create builds, everyone else hits. Zero new infra. Ship this first.
- **PB-B**: on-create freshness check — when a workspace is created, also check the repo's default-branch devcontainer.json hash (already fetched during resolve); if the prebuild for the *current* config is missing, the normal miss path builds it. Already covered by PB-A.
- **PB-C**: background refresher — admin-toggled worker that polls connected repos' default branches (git ls-remote / host API), rebuilds prebuilds whose key drifted, during idle hours. Respects the build queue (PERF-11) so it never starves live IDEs.
- **PB-D**: webhook trigger — only for providers that can reach the box; optional, post-MVP.

### Eviction

Prebuilds are content-addressed so stale ones are just unused images. Add `webforge image gc`: remove prebuild tags not used by any workspace config and older than N days, plus `ws-*` orphans. Wire into install/cron or the idle reaper. Without GC, disk grows unboundedly — this is part of the feature, not optional.

## Evals

| ID | Eval | Method | Pass |
|----|------|--------|------|
| PB-1 | Second workspace, same repo+config | e2e or integration: create ws A (build), create ws B same repo/branch | B's build log shows "using prebuild", no "build image" step time; both `up` on same image ID |
| PB-2 | Config change misses | B with different branch carrying a different devcontainer.json | B builds fresh; A unaffected |
| PB-3 | User-layer change misses | Same repo, different user defaults (size/features) | Different key → separate prebuild; no cross-contamination |
| PB-4 | Concurrent creates, same key | 5 simultaneous creates of same repo | Exactly one `devcontainer build` runs (single-flight/mutex per key); all 5 succeed on the same image |
| PB-5 | Secrets never in prebuild | Secret set + prebuild hit | `podman history`/`inspect` of prebuild image contains no secret values; runtime env injection unchanged |
| PB-6 | GC | Create+delete workspaces, run gc | Orphan `ws-*` and stale prebuild tags removed; in-use tags kept |
| PB-7 | Cold-start delta | Time create-with-prebuild vs create-without on andromeda | Recorded in results; target: prebuild path skips the build step entirely (delta ≈ build time) |
| PB-8 | Refresh (PB-C only) | Change devcontainer.json on default branch, run refresher | New prebuild built; next create uses it; old tag evicted by GC |

## Constraints

- `internal/core` is frozen — the `Runner`/`Engine` seam change goes in a `chore(core)` commit if a contract must change. Prefer adding a method to the existing runner interface used by `workspace.Service` (`BuildRequest`/`Build` signature may need an explicit `ImageTag` field — that's a core type, so chore commit + explanation).
- Build-storm protection (PERF-11) applies: prebuild refresh and concurrent misses must queue, not stampede the CLI.
- Rootless Podman: `podman image exists`/inspect via the Engine API, not shelling out.
- No repo content in the key — if implementation finds itself hashing the clone, the design is wrong; the image doesn't contain the repo.

## Report

Standard block + PB-1..8 results + measured cold-start delta (PB-7) + key-format documentation for operators debugging "why did it rebuild".

### Results so far

`results/e9-prebuilds/result.md` — `TestPrebuildE2E` (real binary, rootless Podman, Postgres):
PB-1..6 green; PB-7 not verified (andromeda cold-start delta); PB-8 not built (PB-C).

Key format: `localhost/<engine prefix>prebuild-<sha256[:24]>:latest`, where the hash covers the
generated `devcontainer.json` (merged features, env, lifecycle, and the locked `--cpus/--memory`
runArgs) plus the base image ref. Repo content, secrets, workspace/user identity are not in the key.

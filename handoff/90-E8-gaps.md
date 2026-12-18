# Part E8 — base image + remaining gap items

Read `handoff/00-CONTEXT.md` first. Small, blocking items that don't fit the eval tiers. Do these early — other parts depend on them.

## Scope

1. **`webforge/base:bookworm`** — the default image in `webforge.yml`/`default-webforge.yml`. Check whether it exists anywhere (`podman images`, build scripts, deploy assets). If not: write the Containerfile/recipe (bookworm base + common-utils + git features + non-root `dev` user + openvscode-server install path expectations + agent hook points per `runtime/` contract), build it, tag it, document how `install.sh`/e2e consume it. Coordinate: E1's E2E-7 wants to re-run against it.
2. **Email verification decision** — implement `/verify` or formally descope. Recommendation in MVP-HANDOFF: descope for MVP (provider-verified email), record the assumption in code/docs. If implementing: 6-digit code, 15-min expiry, single use, unverified can't create workspaces.
3. **`CloneToken`** — currently returns the OAuth token for all providers. GitHub App tokens are post-MVP; just confirm nothing breaks and note it.
4. **`/signup` route** — spec says provider-buttons-only; confirm login covers it or add the thin route.

## Report

Standard block + per-item DONE/BLOCKED + where the base image recipe lives + what E2E-7 needs to pick it up.

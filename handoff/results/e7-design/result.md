# E7 — design conformance (2026-12-21)

## Report — E7

- Evals run: DSN-S1, DSN-V1..V5 (grep + live DOM) — all PASS (see table)
- New artifacts: `tests/design/manifest.json`, `tests/design/conformance.mjs`
- Bugs found: none
- Unverified: pixel-diff tiers DSN-T/S3..S13/C/M/A/P/B (need Playwright + pixelmatch + design baselines; harness scaffold in `tests/design/conformance.mjs` covers the DOM/grep tiers today)
- Commits: (this commit)

## DSN-V copy rules

| ID | Rule | Result | Evidence |
|----|------|--------|----------|
| V1 | never "Codespaces" | PASS | 0 hits in `internal/web/templates/`, `site/src/`, static, Go |
| V2 | no eyebrow labels | PASS | 0 hits in templates; 13 uidev routes checked in DOM |
| V3 | no ALL-CAPS incl. text-transform | PASS | 0 uppercase hits; app.css only has `text-transform: lowercase` |
| V4 | no narrating copy | PASS | 0 narrating phrases in templates or the 13 rendered routes |
| V5 | no inline install commands | PASS (whitelisted) | `site/src/selfhost.html:77` + `site/src/index.html:48` show `curl -fsSL [INSTALL URL] \| sh` — the install command IS the purpose of the self-host page, so it's whitelisted per `handoff/80-E7-design.md`'s recommendation. No install commands in `internal/web/templates/` |
| V9 | no lorem/TODO/placeholders | PASS | only `data-state="todo"` (a build-step state attribute, not copy) |

## DSN-S1 coverage manifest

`tests/design/manifest.json` maps every canvas in `design/screens/*.dc.html`.

- Total canvases: 36 (`*.dc.html`; the spec says 37, the directory holds 36)
- Implemented/mapped: 36 (100%)
- Out-of-MVP tagged: 0
- Frameworks in MVP app set per `docs/HANDOFF.md`, and all have a `webforge-uidev` route or a site page.

## Live DOM pass

`node tests/design/conformance.mjs` against `go run ./cmd/webforge-uidev` (127.0.0.1:8090):

- 13 routes fetched: `/`, `/login`, `/welcome`, `/new`, `/w/9` ×4 tabs, `/w/11/build`, `/settings`, `/admin`, `/signed-out`
- Checks per route: no "Codespaces" text, no eyebrow element above h1–h3, no narrating copy
- Result: 13/13 clean

## Harness

`tests/design/conformance.mjs` (Node 18+, no deps):

- DSN-S1: reads `manifest.json` and compares against `design/screens/*.dc.html`
- DSN-V1..V5: grep rules incl. V5 install-command whitelist for selfhost/index
- Live DOM: fetches uidev routes and checks V1/V2/V4 heuristics in rendered HTML
- Skips DOM tier gracefully when uidev is not running
- Exit code 1 on any failure, so it can gate CI

Run: `go run ./cmd/webforge-uidev &` then `node tests/design/conformance.mjs`

## Diff table

Not applicable yet: pixel-diff baselines need a browser engine (Playwright/pixelmatch) and the design PNGs, which are not part of this harness. Tracked as unverified above.

# Part E7 — design-conformance evals (built UI vs design)

Read `handoff/00-CONTEXT.md` first. Depends on E3 having run (you need working screens + the uidev harness proven). Separate from E3: E3 tests controls *work*; E7 tests the result *looks and reads like the design*.

## Scope

Does `internal/web` output match `design/screens/*.dc.html` (37 canvases), `design/screenshots/*.png`, `design/design-system/tokens.json`, and the copy rules?

## Harness (build this first — it's most of the work)

- Target: `go run ./cmd/webforge-uidev` (in-memory fakes, no infra).
- Playwright + `pixelmatch`. Frozen clock, animations off, local fonts only, network blocked. Viewports: 360 / 768 / 1280 / 1920.
- Baselines: `design/screenshots/*.png` where they exist, else a render of the matching `.dc.html`. Log which screens have neither.
- Fixture mapping: uidev fake data must match canvas content (names, counts, statuses) — write `tests/design/manifest.json` once. Mask dynamic regions explicitly, each mask with a reason.
- Browsers: Chromium + Firefox + WebKit. IDE iframe is out of pixel scope (compare chrome only).
- Put the harness in `tests/design/` (new dir) so it's repeatable.

## Evals

**DSN-T — tokens/pipeline:**
- T1 tokens.json parses, no dupes/unresolved refs
- T2/T3 `web/scripts/tokens.mjs` + `pnpm build` reproduce `internal/web/static/app.css` with zero diff
- T4 no arbitrary Tailwind values (`[#hex]`, `[13px]`) for tokenized things
- T5 no raw hex/rgb in templates/CSS outside tokens
- T6 sizes in rem not px (0 violations outside 1px borders)
- T7–T10 computed styles match tokens (colors, type, spacing, radii)
- T11 mutation test: change one token → rebuild → pixels change → revert
- T12 token contrast pairs: text ≥4.5:1, UI ≥3:1

**DSN-S — screen parity:**
- S1 coverage manifest: all 37 canvases → route or tagged out-of-MVP with reason; print "N of 37 implemented"
- S2 every implemented route has a canvas (0 silent routes)
- S3–S13 pixel diff per screen (login, dashboard, welcome, new+config panel, build, workspace ×4 tabs, IDE chrome, settings, admin, 404/500, signed-out) at the 4 viewports, ≤ baseline (start 2%)
- S14 layout landmarks ±4px; S15 static-text parity (diff empty or whitelisted w/ reason); S16 360px behavior; S17 dark/light if designed

**DSN-C — components:** gallery page per component (C1); status pill = word+dot everywhere (C2); config-layer chips unmistakable — core idea (C3); disabled sizes show reason (C4); log viewer spec (C5); admin meters (C6); fixed-height panels no jump (C7); "(admin disabled)" copy (C8); secrets masked (C9); one icon set/weight (C10); favicon 16px (C11); empty states per copy (C12).

**DSN-M — state matrix:** all workspace states render per design (M1); htmx loading (M2); designed errors (M3); failed-build highlight (M4); idle warning −5m (M5); quota/capacity reasons (M6); provider revoked (M7); 0/1/20/500 workspaces (M8); 120-char truncation (M9); non-admin /admin (M10); SSE reconnect no dupes (M11).

**DSN-X — interaction:** states per canvas (X1); focus ring ≥3:1 (X2); keyboard walk (X3); htmx focus/scroll (X4); transitions + reduced-motion (X5); destructive confirms (X6); tab recounts (X7); CLS=0 (X8).

**DSN-V — copy/voice:** no "Codespaces" (V1); no eyebrows (V2); no ALL-CAPS incl. text-transform (V3); no narrating copy (V4); no inline install commands (V5); errors say what+next, 500 shows ID (V6); one glossary (V7); **every site capacity/speed claim traces to PERF-10/DEP-5 — 0 unsupported** (V8 — coordinate with E2 numbers); no lorem/TODO/placeholders (V9); legal pages real + license-consistent (V10).

**DSN-A — a11y:** axe-core all routes × viewports (A1); contrast ≥4.5:1 rendered (A2); 44px targets @360 (A3); 200%/400% zoom (A4); SR names (A5); live regions for log/idle (A6); forced-colors (A7).

**DSN-P/B — perf-as-design + browsers:** asset budgets, zero external requests, first-paint budget, htmx payload budget, site og:image (P1–5); cross-browser parity + min-browser doc + IDE iframe WS in all three (B1–3).

## Run order

T1–3 → S1/S2 (size the gap first — report "N of 37" early) → V1–5 (cheap greps, hard rules) → S3–S13 → M → A → rest.

## Constraints

- Baselines come from the design's own screenshots/renders — don't baseline against the app itself (that measures nothing).
- Diff budget starts at 2%; report actuals, don't tune thresholds to pass.
- Design *bugs* (canvas contradicts copy rules) get reported, not "fixed" in the app.

## Report

Standard block + coverage manifest result + diff-score table per screen/viewport/browser + copy-rule grep results + a shortlist of worst visual divergences with screenshot pairs.

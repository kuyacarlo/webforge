# E7 — design conformance, cheap greps done (2026-12-18)

DSN-V copy rules vs templates + site:
- V1 "Codespaces": 0 hits in internal/web/templates, site/src, static. PASS
- V3 ALL-CAPS / text-transform:uppercase: 0 in templates; app.css only has `text-transform:lowercase`. PASS
- V9 lorem/TODO/Acme/FIXME in shipped pages: 0 hits. PASS
- V5 inline install commands: site/selfhost + index show `curl -fsSL [INSTALL URL] | sh` — this IS the self-host install page, so it's the page's purpose, not marketing copy. Flagged as a design-rule edge case; recommend whitelisting install/docs pages in the DSN-V5 lint.
- V2 eyebrow labels / V4 narrating copy: not greppable cheaply — needs DOM review (deferred to Playwright pass).

Token/pixel tiers (DSN-T, DSN-S, DSN-C, DSN-M, DSN-A, DSN-P, DSN-B) need the
Playwright+pixelmatch harness — not built yet; see handoff/80-E7-design.md.

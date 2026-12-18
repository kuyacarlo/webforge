# WebForge — design handoff

Self-hostable cloud dev environment (CDE) for any Git host. This bundle is the complete UI design as of 2026-11-23, plus the build handoff.

Live canvas: https://claude.ai/artifact/UA1diqnZDDVmqQ7cEGmK6q

## Contents

```
docs/
  HANDOFF.md          Build handoff for the coding agent: scope, stack, config layering,
                      data model, API, security, screen inventory, plan, done criteria
  SKILL-BRIEF.md      Brief for the agent writing the "frontend designs Karlo hates" skill
design/
  screens/            36 screens as .dc.html + canvas.json (board layout)
  screenshots/        Full-page PNG of every screen at 1440px wide
  design-system/      tokens.json (colors, type, spacing) + README with the reasoning
```

## Screens

| Group | Files |
| --- | --- |
| Core app | Login, Signup, VerifyEmail, SignedOut, Onboarding, Main, NewWorkspace, Building, Workspace, IDE |
| Account | Team, Settings, Notifications, ApiKeys, Billing (Cloud), License (self-hosted), DeleteAccount |
| Instance admin | Admin |
| Ops console (Cloud staff) | OpsUsers, OpsFleet, OpsFlags, OpsAudit |
| Marketing site | Home, Pricing, Education, SelfHost, Docs, Changelog, UpgradeNotes, Help, Contact, Terms, Privacy |
| System | NotFound, ServerError, Unsubscribe |

## Reading the .dc.html files

Each screen is plain HTML with inline styles inside `<x-dc>`, plus a `<script type="text/x-dc">` class whose `renderVals()` returns the data and handlers.

- `{{name}}` inserts a value.
- `<sc-for list="{{items}}" as="x">` repeats its children.
- `<sc-if value="{{flag}}">` renders its children only when the flag is true.
- `onClick="{{handler}}"` wires an event to a function from `renderVals()`.

The files render inside the canvas runtime, not straight in a browser. To see a screen, use the matching PNG in `screenshots/` or open the live canvas. For exact values (colors, spacing, copy, states), read the HTML: it is the source of truth for the look, and `docs/HANDOFF.md` is the source of truth for behavior.

## Still open

- Pricing, quotas and amounts are placeholders: `[PRICE]`, `[HOURS]`, `[AMOUNT]`.
- Brand and legal details: `[DOMAIN]`, `[LICENSE]`, `[COMPANY]`, `[INSTALL URL]`. Terms and Privacy need legal review.
- License choice: BSL 1.1 or AGPL-3.0.
- Open Graph preview image.

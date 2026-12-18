# E8 — gaps

- `webforge/base:bookworm`: **built** (`images/base/Containerfile`, `podman build -t webforge/base:bookworm images/base`). Bookworm-slim + git/curl/ca-certificates + `dev` user (uid 1000) + `/workspaces`. Used as `defaults.image`.
- `/signup`: aliased to the login handler (`internal/web/handler.go`) — provider-buttons-only signup, no separate page needed.
- Email verification: **descope recommended** — all signup is via OAuth providers whose emails are provider-verified. Decision recorded in MVP-HANDOFF.

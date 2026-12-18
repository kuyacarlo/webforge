# E1 — Podman e2e

Date: 2026-12-18. Host: andromeda-class rootless Podman 5.8.9, test PG on :55432.

Command: `WEBFORGE_E2E=1 WEBFORGE_TEST_DATABASE_URL=... DOCKER_HOST=unix:///run/user/1000/podman/podman.sock go test ./e2e/ -v`

Result: **PASS — 5/5** in 274s.

- CPU above the locked size is capped and the log says so: PASS
- devcontainer builds and the Config tab shows the layer of every field: PASS
- idle workspace stops on its own and its volume survives stop and start: PASS
- no devcontainer boots on the base image and opens the IDE: PASS
- port 3000 reachable by the owner only: PASS

Fixes this round: Config tab parses the stored `resolved_json` object shape
(`fields[]` with path/value/layer/note) — `internal/web/pages_workspace.go`;
`/signup` alias added in `internal/web/handler.go`; e2e image-label assertion
moved to the workspace that actually builds a devcontainer image.

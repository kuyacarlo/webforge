# Workspace runtime

Mounted read-only at `/opt/webforge` in every workspace container. Build it with:

```sh
scripts/build-runtime.sh <outdir>    # WEBFORGE_ARCH=amd64|arm64, WEBFORGE_CACHE_DIR
```

Layout: `bin/webforge-agent` (static Go), `bin/start`, `bin/hook`, `openvscode-server/`
(pinned release, sha256-checked, cached in `~/.cache/webforge`). Re-running only
rebuilds the agent and scripts; the IDE is re-extracted when the pinned version changes.

## Starting a workspace

Either as the container command (`/opt/webforge/bin/start`, stays in the foreground and
forwards SIGTERM) or by `exec` into a running container (`/opt/webforge/bin/start --detach`).
Running it again while both processes are alive does nothing.

Env the engine passes into the container:

| Variable | Required | Meaning |
| --- | --- | --- |
| `WEBFORGE_API_URL` | yes | API base reachable from the container; the agent posts to `/agent/heartbeat` |
| `WEBFORGE_AGENT_TOKEN` | yes | bearer token for the heartbeat; removed from the IDE's env |
| `WEBFORGE_WORKSPACE_ID` | yes | positive integer |
| `WEBFORGE_IDE_TOKEN` | recommended | IDE connection token the proxy sends as `?tkn=`; generated and kept in `$WEBFORGE_STATE_DIR/ide-token` if unset |
| `WEBFORGE_USER` | no | user to drop to when started as root (e.g. the devcontainer `remoteUser`) |
| `WEBFORGE_FOLDER` | no | folder the IDE opens, e.g. `/workspaces/<repo>` |
| `WEBFORGE_POST_START_COMMAND` | no | run once per container start; status reported as `postStartCommand` |
| `WEBFORGE_IDE_PORT` | no | default 3100 |
| `WEBFORGE_STATE_DIR` | no | logs, pids, token, `hooks.status`; default `/tmp/webforge` |
| `WEBFORGE_HEARTBEAT_INTERVAL`, `WEBFORGE_IGNORE_PORTS` | no | agent tuning (Go duration, comma list) |

The IDE always runs with `--connection-token-file`; requests without the token get 403.

Other lifecycle hooks report through `bin/hook run <hookName> '<command>'` or
`bin/hook set <hookName> pending|running|ok|failed`, which appends to `hooks.status`.

## Images

Verified on rootless Podman with `debian:bookworm-slim` and `ubuntu:24.04`: agent and IDE
run as the workspace user, the IDE answers 302 with the token and 403 without, and a
container restart relaunches both and reruns postStart.

Alpine (musl) runs the agent only. openvscode-server ships a glibc Node and node-pty:
with `gcompat` the bundled Node fails on `fcntl64`, and with Alpine's own `nodejs` the
editor loads but opening a terminal segfaults in node-pty. Use a glibc base image.

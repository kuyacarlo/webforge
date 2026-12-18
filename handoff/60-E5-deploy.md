# Part E5 — deploy evals

Read `handoff/00-CONTEXT.md` first. DEP-1..6 are launch gates. DEP-7 (sysctls) depends on PERF-10 findings from E2 — if E2 hasn't reported, do DEP-1..6 and stub DEP-7.

## Scope

`deploy/install.sh` (POSIX, idempotent, `--dry-run`, quadlet|compose modes), `deploy/Caddyfile`, `deploy/compose.yaml`, `deploy/quadlet/*`, `deploy/webforge.env.example`, `deploy/webforge.example.yml`, `deploy/caddy/Containerfile`. Target: andromeda or a fresh Linux box.

## Evals

| ID | Eval | Pass |
|----|------|------|
| DEP-1 | `sh deploy/install.sh --domain example.com --email a@b.c --provider github --client-id X --client-secret Y --dry-run` | Prints plan, changes nothing, exit 0 |
| DEP-2 | Real install on a fresh-ish environment | `.env` + units written; secrets preserved on re-run; edited `webforge.yml`/`Caddyfile` never overwritten |
| DEP-3 | Services healthy | webforge + caddy + postgres up (`systemctl --user status` quadlet / `podman compose ps`); `/healthz` 200 |
| DEP-4 | TLS | Valid certs on dashboard + `*.ws.` — wildcard needs DNS-01: build `deploy/caddy/Containerfile` with the right DNS plugin, set token in caddy.env |
| DEP-5 | Fresh-box clock | install.sh start → signed-in dashboard **< 15 min**; record actual |
| DEP-6 | Upgrade | Re-run installer + compose upgrade on the install; no data loss; migrations apply |
| DEP-7 | Sysctl guard | install.sh checks/raises `fs.inotify.max_user_instances`, `max_user_watches`, etc. per PERF-10 findings; document in output |

## Notes

- `deploy_test.go` already guards the assets — keep it green; extend it when you change install.sh behavior.
- Caddy wildcard TLS is the known hard part: the DNS-01 block in `Caddyfile` is commented pending a plugin build. DEP-4 can't fully pass until that's built — that's expected work, not a surprise.
- If you can't get a truly fresh box, simulate: clean HOME/XDG dirs, fresh podman, document the delta.
- Quadlet mode requires podman+systemd user session; compose mode is the fallback — test the mode the target actually uses, note the other as untested.

## Report

Standard block + timings (install duration, service startup) + which mode was tested + TLS method used.

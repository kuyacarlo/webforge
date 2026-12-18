# Part E4 — security evals (launch gates)

Read `handoff/00-CONTEXT.md` first. Mix of unit-testable checks and live/proxy checks. SEC-1..8 are MVP launch gates.

## Scope

Browser-IDE-on-public-subdomains is the threat model: cookie scope, proxy-enforced visibility, workspace isolation, CSRF, secrets hygiene, resource caps, clone scoping, host-header spoofing — plus SEC-9: re-run auth checks *under load* (coordinate with E2 if PERF-6/7 exist).

## Evals

| ID | Eval | Method | Pass |
|----|------|--------|------|
| SEC-1 | Cookie scope | Inspect Set-Cookie on dashboard vs `*.ws.` responses; trace the port-cookie redirect | Session cookie dashboard-host only; port cookie short-lived + host-scoped; nothing on parent domain |
| SEC-2 | Port visibility | private/org/public matrix through the proxy incl. WS upgrade | Enforced in proxy, not container; anonymous → login redirect; other user → 403 |
| SEC-3 | Cross-workspace isolation | From workspace A, probe workspace B's ports + agent endpoint | Unreachable (separate networks) |
| SEC-4 | CSRF | POST/DELETE to write routes without/with bad `X-CSRF-Token` | Rejected; GETs unaffected |
| SEC-5 | Secrets hygiene | Grep logs/build logs/`podman inspect`/image history for token patterns; review `secretbox` usage | AES-GCM at rest; tokens never in logs/images/volumes |
| SEC-6 | Caps | devcontainer.json requesting `privileged`, `capAdd`, host `mounts`, `runArgs`; oversized resources | Ignored/denied per `runArgs: deny`; `dev` user; cgroup limits match size |
| SEC-7 | Clone scoping | Inspect clone URL/args in build logs; check image + volume for token residue | Depth-1 + scoped token; not persisted |
| SEC-8 | Host-header spoofing | Requests with `Host: evil.example.com`, `foo.ws.other.com`, lookalikes | No routing to a workspace; 404/redirect |
| SEC-9 | Under-load auth | During PERF-6/7/8 load (or a manual burst), re-run SEC-2 + SEC-4 spot checks | No auth bypass under concurrency |

## Method

- Many of these are already covered by `internal/proxy/proxy_test.go`, `internal/api/workspaces/workspaces_test.go`, and the e2e suite — **first map existing coverage**, then write tests only for gaps (TDD where new).
- Live-only checks (SEC-1, SEC-3) can run against `webforge-uidev`? No — uidev has no real proxy/containers. Use the e2e harness or a live install; if neither is available, mark BLOCKED with what's needed.
- Evidence: packet/response captures or test names, saved under `handoff/results/e4-security/`.

## Constraints

- Security fixes take priority over features; a failing SEC eval blocks MVP.
- Don't weaken a check to make it pass — if the design itself is wrong (e.g., cookie model), report it as a design bug.

## Report

Standard block + coverage map (which SEC evals were already tested where) + gap tests added + live-check status.

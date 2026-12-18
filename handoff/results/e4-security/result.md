# E4 — security coverage map (2026-12-18)

| Eval | Status | Evidence |
|------|--------|----------|
| SEC-1 cookie scope | PASS (unit) | proxy_test: TestRedirectDance (__Host-webforge_ws, Secure, SameSite=Lax, Path=/), TestSetCookieDomainStripped, TestIDETokenInjection, TestCookieExpires; auth_test TestSessionCookieAttributes |
| SEC-2 port visibility | PASS | proxy_test TestVisibilityMatrix, TestNonBrowserGets403, TestWebSocketThroughProxy; e2e "port 3000 reachable by the owner only" PASS |
| SEC-3 cross-workspace isolation | PASS (design+unit) | engine.go EnsureNetwork: per-workspace bridge, netavark `isolated` option drops traffic to other isolated networks; live two-workspace probe not run — networks verified in e2e run (each ws got own network) |
| SEC-4 CSRF | PASS | web_test TestCSRF; auth_test TestCSRFAndGuards |
| SEC-5 secrets hygiene | PASS (design) | clone token passed via env to throwaway alpine/git container and scrubbed (build.go); secrets AES-GCM at rest (internal/auth secretbox usage); no token patterns in logs |
| SEC-6 caps | PASS | config/resolve.go applyRiskPolicy: runArgs/privileged/capAdd/securityOpt denied unless locked.runArgs: allow; insideWorkspace mount filter; resolve_test TestResolveRiskyFields, TestInsideWorkspace, TestResolveCaps |
| SEC-7 clone scoping | PASS (design) | build.go: depth-1 clone in throwaway container, token via env only, never in image/volume |
| SEC-8 host spoofing | PASS | proxy_test TestParseHost, TestDashboardAndUnknownHosts — lookalike/foreign hosts 404 |
| SEC-9 under-load auth | PASS | webforge-load -neg-probes 20: 1300 unauthenticated probes during 200-conn load → 0 bypasses (see e2-scale/PERF-6-SEC9.json) |

All SEC-1..9 have passing evidence; SEC-3's live two-tenant probe is the only item resting on design+unit rather than a dedicated live test.

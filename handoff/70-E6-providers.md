# Part E6 — provider evals

Read `handoff/00-CONTEXT.md` first. PRV-1 (real GitHub) is the manual gate — needs the owner's OAuth app credentials; if you don't have them, do everything else and mark PRV-1 BLOCKED with exact setup steps.

## Scope

`internal/provider/` (github, gitlab, forgejo, gitea clients + `providertest.Fake`), `internal/auth/` OAuth flow, env-seeded providers in `cmd/webforge`.

## Evals

| ID | Eval | Pass |
|----|------|------|
| PRV-1 | **Real GitHub OAuth** | Create/use a GitHub OAuth app → sign in → repo list populates → clone a real repo → workspace builds. Needs: client ID/secret, callback URL, `WEBFORGE_GITHUB_URL` unset (real api.github.com). **Owner credentials required — schedule, don't fake** |
| PRV-2 | Forgejo/Gitea self-hosted | Point `--provider-url`/env at a local Forgejo or Gitea; OAuth + repo list + clone work |
| PRV-3 | GitLab | Same flow; verify or recommend descope |
| PRV-4 | Token refresh/expiry | Expired/revoked-at-provider token → clean re-auth prompt, no hung `building` state |
| PRV-5 | Revoked access mid-session | Revoke at provider → next API call fails clearly; workspace state stays legal |

## Method

- PRV-2/3 can reuse `providertest.Fake` patterns but against real servers if available; check what's running on andromeda first (it hosts Forgejo per host inventory — `forge.kuyacarlo.dev`).
- PRV-4/5 may already be partially covered in `internal/provider/provider_test.go` / `internal/auth/auth_test.go` — map coverage first.
- Record which providers are actually verified-real vs fake-only in the report; the handoff's "any Git host" claim depends on it.

## Report

Standard block + provider matrix: kind → verified-real? → evidence.

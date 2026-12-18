# Part E0 — static / unit evals

Read `handoff/00-CONTEXT.md` first. **No live infra needed.** Safe to run in parallel with everything except anything that edits the same files.

## Scope

Prove the tree compiles, all unit tests pass, generated assets are current, and the focused truth-table suites (config merge, state machine, secrets) behave. This is the gate every other part assumes.

## Evals

| ID | Command | Pass |
|----|---------|------|
| E0-1 | `go build ./...` | exit 0 |
| E0-2 | `go test ./...` | all `ok`, no FAIL (note: e2e skips without env) |
| E0-3 | `go vet ./...` | clean |
| E0-4 | `cd web && pnpm install && pnpm build` | `internal/web/static/app.css` regenerated, no errors; `git status` shows only expected diffs |
| E0-5 | `cd site && pnpm install && pnpm build` | `site/dist/` populated |
| E0-6 | `scripts/build-runtime.sh /tmp/wf-runtime-$$` | contains `bin/webforge-agent`, `bin/start`, `openvscode-server/` |
| E0-7 | `./scripts/test-db.sh` then `WEBFORGE_TEST_DATABASE_URL=<dsn> go test ./migrations/ ./internal/store/` | ok |
| E0-8 | `go test ./internal/config/ -v` | all table cases pass (layer tracking, caps, feature/forwardPorts merge) |
| E0-9 | `go test ./internal/core/ -v` | illegal state transitions rejected |
| E0-10 | `go test ./internal/secretbox/ -v` | round-trip ok; ciphertext ≠ plaintext |

## Fix policy

- Test failures: fix the code, not the test, unless the test is wrong — then say why in the report.
- Generated-asset drift (E0-4/5): commit the regenerated output if it's meant to be checked in; check `git log`/`.gitignore` first to see the convention.
- Do NOT touch `internal/core` contracts; if a failure forces it, stop and report.

## Report

Standard report block + a table of every eval ID → PASS/FAIL with evidence (command output tail).

# Browser E2E gate: a "rendered" self-test that never loaded the app, then a tmux socket race only CI could see

**Date**: 2026-12-09 14:40
**Severity**: Medium
**Component**: `tests/browser` (Playwright specs for `apps/mobile/web`), `hostd --sandbox-serve`, `selftest` sandbox, `internal/session` tmux tests, `scripts/gate.sh`, `.github/workflows/gate.yml`
**Status**: Resolved. CI green on `test/browser-e2e-gate` (branched from `refactor/ports-and-adapters`). Not merged. Plan: `plans/261209-1329-browser-e2e-gate/`

## What Happened

Nothing in automation ever ran `apps/mobile/web/app.js`. The self-test `hud` step printed "Work tab … rendered", but it only drew a PNG in Go (`internal/snapshot`) and checked for more than 12 colours. `a6930bd` rewords that step so it says it checks hostd's own dashboard image. The step name and report JSON are unchanged.

The real gate came next. `4450d81` adds `hostd --sandbox-serve`: it starts the self-test sandbox, prints one JSON line `{url, token, repo}`, and removes the sandbox on SIGINT, SIGTERM, SIGHUP, or when the daemon dies. `efd9394` adds five Playwright specs on WebKit with the iPhone 15 preset: connect, approve, question, reply, new-task. `abd965f` adds `scripts/gate.sh fast|full` and a GitHub Actions workflow. `62b5617` fixes the CI failure described below.

## The Brutal Truth

The original gap was a lie we told ourselves. A self-test said the phone UI was checked, and it checked nothing about the phone UI. The reword makes the report honest. It does not close the gap. The specs do.

The CI debugging cost more time than the feature. The first run failed on `TestResizeRefusedWhileClientAttached`, a unit test that predates this branch, with `tmux set-option: server exited unexpectedly`. The rerun failed too. I could not reproduce it in Docker on Debian tmux 3.5a, or on Ubuntu 24.04 tmux 3.4 (arm64 and emulated amd64, 2 CPUs, 150+ loops, full suite 3x). The runner failed 2 of 2.

Git hygiene also bit me. A global `~/.gitignore_global` hid `scripts/gate.sh` and `package-lock.json`, so plain `git status` showed nothing. The lockfile pointed at the corporate npm proxy. The staged roadmap hunk landed mid-sentence after `git apply --cached --unidiff-zero` shifted offsets. The first push was rejected because the OAuth token lacked `workflow` scope.

## Technical Details

- Spec proof: `git revert` of `a2d2016`, `cfa5915`, `8d1d487` conflicted because the code had moved on. I removed each fix's lines in a scratch worktree instead. Without them, new-task created 2 tasks per double tap, approve saw "Needs approval", and approve kept 1 unread item. Not covered: `a2d2016`'s 45 s launch timeout, since the sandbox remote is local.
- Specs: Playwright `webServer.wait.stdout` named groups feed `process.env.SANDBOX_*`; `gracefulShutdown: SIGTERM`. Local: 6/6, 5 runs plus `--repeat-each=5` green, ~6 s.
- CI race: both resize tests used socket `pa-test-<pid>`. The second started a server while the first's killed server was still exiting. `62b5617` gives each test its own socket and removes it. Run 48252579792 is green: E2E 58 s, browser 6/6 in 16.7 s.
- Socket leak: tmux 3.8 `kill-server` leaves the socket under `/tmp/tmux-<uid>`, outside the sandbox dir. 263 dead `pa-selftest-*` sockets since 2026-11-29. `0f81251` removes them in `Sandbox.Close`.
- Red-path check: run 48253232757 on a deleted side branch failed on the broken spec and uploaded `playwright-48253232757` (report, screenshot, trace.zip, 1.68 MB).

## What We Tried

- Rejected: disabling Claude/Codex in the sandbox. They stay registered (localhost + token), so the docs say "mock agent by default" instead. The user chose the reword.
- Rejected: reverting the guarded fixes. Conflicts made it unreliable, so the scratch-worktree removal was the proof.
- Rejected: retrying the CI run hoping for green. The rerun failed the same way, which is when I stopped guessing and changed one variable.

## Root Cause Analysis

Two separate causes. First, we had no automated path to the phone web app, so a check named after the UI could pass without touching it. Second, `TestResizeRefusedWhileClientAttached` and its sibling shared one tmux socket name, so tests raced on a server that was still exiting. The runner's timing exposed a race the local machines could not. It was not a new bug. It was an old, shared-state test that nobody had seen fail.

## Lessons Learned

- A check's name must match what it executes. "Rendered" means something was rendered in the browser.
- Tests that touch external shared state (tmux sockets, ports, temp paths) need a unique name per test, plus cleanup. Shared names are a flake waiting for slow CI.
- When a fix is "probably the cause", change one variable and run CI. Local green does not prove the runner is fixed.
- Check `git status --ignored` and the staged diff after any scripted hunk staging.

## Remaining Limits / Follow-ups

- 73 dead `pa-test-*` sockets and some probe sockets remain in `/tmp/tmux-502`. Not deleted, because the user did not approve that.
- The 45 s launch timeout from `a2d2016` has no spec coverage.
- The branch is not merged. Merge decision and `main` CI expectations are still open.

## Next Steps

- User: approve or deny deleting the leftover `/tmp/tmux-502` sockets.
- Owner of the merge: decide whether `test/browser-e2e-gate` lands before phase work resumes, and confirm the Claude/Codex mock-agent wording in `docs/testing.md`.
- Before the sandbox remote can leave localhost, add coverage for the launch timeout.

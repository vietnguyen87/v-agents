# Leaf modules behind ports: threading ctx made a cancelled request look like a bad token

**Date**: 2026-12-08 23:58 – 2026-12-09 07:45
**Severity**: Low (internal refactor; one auth regression caught in review before merge)
**Component**: `security`, `usage`, `resource`, `command`, `workspace` (registry), new `sysmetrics`, `storage/sqlite`, `api`, `app`, `cmd/hostd`
**Status**: Implemented and tested (unit, race, golden JSON, e2e self-test 17/17); phase 4 of `plans/261208-2234-clean-architecture-refactor/`

## What Happened

Phase 4 of the ports-and-adapters refactor, one commit per module. Tokens and the audit log, usage, host metrics, the repository registry and command history now go through repositories in `storage/sqlite`. gopsutil moved into the new `internal/sysmetrics` adapter behind `resource.Sampler`. security, usage, resource and command take a `domain.Clock`. command reaches task, usage, host and repositories through small interfaces it declares. Archtest dropped four packages from its allowlist; `workspace` keeps only `os/exec` until the git adapter in phase 7. Coverage: resource 0 → 94%, usage 0 → 100%, command 37 → 90%.

## The Brutal Truth

Giving `TokenStore.Verify` the request's ctx looked harmless. But `Verify` treats any lookup error as a bad token. Before, GORM ran without a ctx, so a cancelled request could not fail the lookup. Now one could, and the phone app cancels requests all the time (navigation, app sent to the background). Each cancellation became an `auth.failed` row, and three of them locked the address out for bad tokens. Every test passed, because the in-memory fakes ignored ctx. The reviewer reproduced it against real SQLite. Fixed in `8cd5ecc`: the lookup uses `context.WithoutCancel`, and the fakes now fail on a cancelled ctx the way the database does. The new tests fail when the fix is removed. That was checked by reverting the fix locally.

## Technical Details

- Records of something that already happened ignore the caller's cancellation: `Auditor.Record`, the command history, audit and doctor event, and the token lookup. The transaction carried in ctx is still joined.
- `domain.SystemClock` is `time.Now().UTC()`, and `UTC()` drops Go's monotonic reading. Lockout, alert cooldown and confirmation expiry therefore follow wall-clock steps now. The windows are minutes, so the user accepted this and it is documented.
- Detecting a duplicate repository from the `UNIQUE` text of the DB error moved into the sqlite adapter, which returns `workspace.ErrRepositoryExists` with the same message.
- Command handlers now take `(ctx, Context)`, instead of hiding ctx inside `command.Context`.
- `Result.Data` of task commands still holds `storage.Task`, so its JSON is unchanged. Mapping it to DTOs waits until task returns domain types (phase 6).

## Root Cause Analysis

Adding a ctx to a call does more than pass something through: it gives the call a new way to fail. `Verify` already turned every error into a security event, so the new failure became a security event too. The fakes could not show it because they ignored ctx.

## Lessons Learned

- When a call gains a ctx, find out what its error path does with a cancellation before passing a request ctx in.
- A fake for a ctx-taking port should fail on `ctx.Err()`, or tests of cancellation behaviour prove nothing.
- A test for a fix only counts if it fails with the fix reverted. Do that check once.

## Next Steps

- Phase 5 (approval) is next; phase 6 (task) then threads ctx where phase 4 left `context.Background()` and maps `Result.Data` to DTOs.
- Seen in review, from before this phase: the command result is cut to 4000 bytes before redaction, pending confirmation tokens are never pruned, `TokenStore.Count` returns 0 on error, and `Rotate` is two writes rather than one transaction.

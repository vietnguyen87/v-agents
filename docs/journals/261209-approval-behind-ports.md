# Approval behind ports: the refactor was easy, the race it exposed was not

**Date**: 2026-12-09 09:56
**Severity**: High (pre-existing race could report a phone "approved" while the agent showed its own prompt; one self-inflicted test loss caught before commit)
**Component**: `approval`, `storage/sqlite` (new `approval_repo.go`), `api`, `task` (runtime hook), `archtest`
**Status**: Resolved in `5470c05`; follow-ups open. Phase 5 of `plans/261208-2234-clean-architecture-refactor/`

## What Happened

Phase 5 of the ports-and-adapters refactor, two commits. `5a31675` moves approval storage behind `approval.Repository` (`Insert`, `Get`, conditional `SetStatus`, `ExpireAllPending`, `PendingForTask`, `List`, `ByIDs`) with `domain.Clock` injected. `approval.Manager` keeps the rules and the in-memory waiters. The api row adapter `approvalRowDTO` is gone, and `approval` left the archtest allowlist. `5470c05` fixes a waiter race that the new race tests exposed. The race was already in HEAD.

## The Brutal Truth

The port itself was the easy part. The race was not. The old closers removed the waiter before their conditional update, so a phone decision could land on a waiter nobody would signal. Worse, a decision landing as the hook timer fired was reported to the phone as `200 approved` while the agent showed its own terminal prompt. That is a lie to the user, and it had been there the whole time.

I also broke my own tests. While rewriting the race test, a range-based text replacement ate everything from `TestDecisionRacingCancelAndTerminalAnswer` to the end of the file. Eight tests the tester had just added were gone. I had not checked the function list. The reviewer caught it because coverage fell from 99.5% to 91.6%.

## Technical Details

- Race window: `Decide` reads `waiting=false` after `CancelForTask` deleted the waiter, then calls `Expire`. Result: row expired, hook never signalled.
- Timer window: `Decide` takes `ch` before `Expire`, wins `SetStatus`, sends into a buffered channel nobody reads. Phone gets 200, hook returns empty.
- The 200-iteration race test passed on HEAD in the review run. The deterministic tests did not: `TestCancelLosingToDecisionStillSignals`, `TestCancelLosingToTerminalAnswerStillSignals`, `TestExpiryRacingDecision`, using a repo `beforeSet` hook to insert the competitor between read and write. They fail on HEAD and pass with the fix.
- Task-level tests drive `onPermission` through a wrapped SQLite repo: `TestDecisionAtTheDeadlineReachesTheHook`, `TestDeadlineWithoutSignalGivesNoAnswer`, `TestHookLeavingReleasesItsWaiterWhenTheWriteFails`. Removing the grace wait or the `Release` makes the matching test fail.
- Fix rule: only the call whose conditional update changed the row takes and signals the waiter. `onPermission` waits `lateDecisionGrace` (2 s) for a late winner. `Manager.Release` drops the waiter when the hook stops listening, so a failed write cannot leave a decision marked delivered to nobody.
- Test funcs in `approval_test.go`: 19 at `5a31675`, 22 at `5470c05` (3 added, none lost).

## What We Tried

- Following the plan's `approval.Service` name and `service.go` split. Rejected: phase 4 kept `Auditor`/`Tracker`/`Inbox`, and `docs/architecture.md` names `approval.Manager`. Only `risk.go` was split out.
- Bulk `Pending(id, taskID)` and `CancelForTask` repo methods. Rejected: a bulk `UPDATE ... WHERE task_id` cannot say which rows changed, and closing a waiter depends on exactly that. Validation stays in the service.

## Root Cause Analysis

The closers used "delete the waiter, then write" ordering. HEAD had the same ordering, and the tests never covered an interleaving. A race test that passes 200 times is not evidence that the window is closed.

## Lessons Learned

- A race test that passes on the old code proves nothing. Write one deterministic interleaving per race, and confirm it fails on HEAD.
- After any scripted or range-based edit to a test file, diff the `func Test` list against HEAD. Do not trust the diff hunk.
- Put the state change first and the side effect (signal, close) second, and let only the winner do the side effect.

## Remaining Limits / Follow-ups

- DB read error during a decision surfaces as `ErrNotFound` (404), not 5xx. Intended per the code comment; confirm it is the API contract.
- `CancelForTask`, `ExpireAllPending` and the close paths drop store errors without logging.
- An expiry caused by a late phone decision writes no `approval.expired` audit and no notice.
- A decision that wins the write at the same instant the hook disconnects is recorded as delivered. This is inherent at the HTTP boundary and was the same before.
- Phase 6: the runtime timer uses the wall clock while expiry uses the injected `Clock`; task's narrow approval port must include `Release` (already called in `runtime.go`).

## Next Steps

- Phase 6 (task) owns the remaining `context.Background()` calls and the narrow approval port. Owner: next session.
- Decide whether the 404-on-read-error and silent-store-error behaviour should change. Needs a product call before phase 7.

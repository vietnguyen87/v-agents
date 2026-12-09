# Event bus and notifications behind ports: the refactor briefly made a privacy setting fail open

**Date**: 2026-12-08 23:25 – 2026-12-09 00:10
**Severity**: Low (internal refactor; one privacy regression caught in review before commit)
**Component**: `event`, `notification` (+ new `notification/webpush`, `notification/webhook`), `storage/sqlite`, `domain.TxRunner`, `api`, `app`
**Status**: Implemented and tested (unit, race, golden JSON, e2e self-test); phase 3 of `plans/261208-2234-clean-architecture-refactor/`

## What Happened

Phase 3 of the ports-and-adapters refactor. The event bus and all notification code no longer touch GORM or HTTP. `event.Bus` stores through `event.Store`, runs projectors (`func(ctx, domain.Event) error`) in the event's transaction, and fans out after the commit through a new `TxRunner.AfterCommit`. The notification package now holds only rules: the Inbox projection, subscription ownership and cap, alert text and alert routing. Web Push and the Teams webhook became adapter packages that implement `notification.Sender`. task stopped writing the `notifications` table itself; it now goes through `Inbox.MarkWaitingInputRead`. Archtest dropped `event` and `notification` from its allowlist.

## The Brutal Truth

To make alerts generic, I had `Alerts` always compose the agent's reply excerpt and leave stripping it to each sender. Both senders strip it correctly, and their tests pass. But the default had flipped: a future sender that forgets to strip would send agent output off the host with every `include_excerpt` setting off. Every test was green; only the reviewer saw it. It is fixed now: `Alerts` composes the excerpt only when some destination may carry it, and a test checks that with both settings off no sender ever receives it.

## Technical Details

- `AfterCommit` work runs after the outermost `WithinTx` returns, so the single pooled connection is free again, and it is dropped on rollback. It takes no ctx on purpose: the tx ctx is dead by then.
- `Bus.mu` is gone. With one connection, transactions are already serialised; the reviewer ran 100 concurrent publishes on one session and got session_seq 1..100.
- `sqlite` now imports `event` and `notification` (for `Query` and `Filter`), so their in-package tests can no longer import `sqlite` (import cycle). DB-bound tests moved to `storage/sqlite/*_repo_test.go` and drive the real Inbox and Subscriptions. Rule tests use in-memory fakes. Side effect: coverage of thin pass-through methods is counted under `sqlite`, not `notification`.
- Web Push records delivery results with `context.WithoutCancel`, because the send's 15 s deadline would otherwise make the "timed out" write itself fail.
- VAPID key creation no longer needs a transaction: insert-if-absent plus a read back still makes concurrent first uses agree.
- The 23 `Publish` callers in task, command and resource pass `context.Background()` until phase 6 threads ctx.

## What We Tried

- A first plan for the commit split (event first, notification second) could not be green in between: once `sqlite` imports `event`, every notification test that imports `sqlite` breaks. So the split is by layer: `AfterCommit` alone, then everything else.

## Root Cause Analysis

Moving a policy decision ("may this alert carry agent output?") from the caller into each implementation changes the default from deny to allow. Tests written per implementation cannot see that.

## Lessons Learned

- When a privacy or security choice moves behind an interface, keep the deny-by-default decision at the call site and test it there, not only in each implementation.
- Before planning the commit split of a refactor, check which packages' tests will import the new adapter.

## Next Steps

- Phase 6: deliver live events in `seq` order. This bug predates the refactor: two publishers can fan out N+1 before N, and the WS stream and the alert loop then skip N until the client reconnects. It is now a phase 6 requirement.
- Phases 4 (leaf modules) and 5 (approval) are next and independent of each other.

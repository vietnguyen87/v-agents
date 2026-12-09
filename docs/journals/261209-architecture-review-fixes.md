# Architecture review fixes: a locked database looked like a deleted task

**Date**: 2026-12-09 21:46 – 22:24
**Severity**: Medium (found in review, no production incident; the count bug fails silently)
**Component**: `task`, `notification`, `api` (`inbox_state.go`, error mapping), `app`
**Status**: Resolved on `refactor/architecture-review-fixes` (4 commits). Not merged, PR pending. Plan: `plans/261209-2146-architecture-review-fixes/`

## What Happened

Three gaps from the 2026-12-09 architecture review, plus one hidden bug the review surfaced. `5727a21` turns task store failures into 503 instead of 404, and stops launching tasks when the active count cannot be read. `204fc6c` fixes `FindByPrefix`, used by chat commands, which returned the raw driver error. `257c2f5` moves the Inbox open/outcome rules from `api` into `notification.ItemStates`. `dd909bb` splits the 23-method `task.Worktrees` port into five ports composed into `task.Workspace`. No JSON or DB schema change, and no golden testdata changed.

## The Brutal Truth

The store-error bug is the embarrassing one. `Get` turned any error into `ErrNotFound`, so a locked SQLite database told the phone the task was gone. The same kind of failure in `CountActive` was logged and counted as zero busy slots, so the scheduler would start tasks past `MaxConcurrent` exactly when the database was struggling. Nothing caught it because no test covered the failure path.

The `FindByPrefix` miss is worse in a different way. I had reviewed the plan that said "store errors become 503", and I still missed that chat commands go through a second lookup. The reviewer rated it Low. It is not low: a locked DB produced a 400 with driver text in the response.

The Inbox and port-split work was the dull part, and that was fine.

## Technical Details

- Old `Get`: `if err != nil { return t, ErrNotFound }`. Now `ErrNotFound` passes through, anything else is logged with the task id and returned as `task.ErrUnavailable`, which `fail()` maps to 503.
- Old `activeCount`: returned `0` on error. Now returns `ErrUnavailable`. Start and Resume check it before the audit record or closing the old session. `schedule` returns when the count is unreadable and retries on the next poll.
- Old `Archive`/`RemoveWorktree`: `t, _ = lc.Get(ctx, id)`. A failed re-read returned an empty task with `nil` error. Now `reread` falls back to the caller's copy with the committed change applied.
- `FindByPrefix`: a `WithIDPrefix` error is logged and returned as `ErrUnavailable`.
- `fail()` still defaults to 400 on purpose. Many validation errors are plain `errors.New`.
- Inbox: `ItemStates` moved unchanged; `api` keeps the three batch reads. Coverage: `notification` 75.5% → 78.5%, `api` 70.6% → 69.9% (rules left it), `task` 80.2% → 81.1%.
- Workspace: 23 methods → Repos 2, GitFacts 8, StartPoints 4, Diffs 4, Worktrees 5. `diffTarget` takes only `GitFacts`.

## What We Tried

- Changing `fail()`'s default to 500. Rejected: validation errors would have become 500s.
- Five separate workspace fields in `Deps`. Rejected: more wiring in `app.go` and every test helper, no runtime gain. One composed `Workspace` field instead.
- Moving Inbox loading into `notification` too. Rejected: two new ports for one caller.
- The fake could only fail the next call of an op, so the "second read fails" case after Archive was not expressible. Added `failAfter(op, n, err)`.
- My first "before" coverage for `notification` came from `git stash`, which does not stash untracked files. The run included the new, untested `item_state.go` and read 66.4%. The real base is 75.5%, measured in a clean worktree of origin/main.

## Root Cause Analysis

The error paths were written as "log and continue with a zero value": `t, _ =` for re-reads, `n, _` for counts. The `int64` and `Task` return types had no way to say "unknown". A count of zero is a green light for a scheduler, so the lie was dangerous, not cosmetic.

## Lessons Learned

- A function that returns a zero value on error is deciding for its caller. For a limit check, zero means "go ahead". Return the error.
- When you add a sentinel, grep every call site of that store. `FindByPrefix` was a second path to the same table, and the plan missed it.
- A fake that cannot fail the Nth call cannot test a re-read. Build that into the fake first.
- `TestPollSkipsATaskItCannotRead` passes on HEAD. It stays as a guard, but it proves nothing about this change.
- Measure baselines in a clean worktree of the base commit. `git stash` leaves untracked files in place and skews the "before" number.
- To prove a test fails, revert only the hunk. Stashing a whole file broke the build for a while.

## Left As Is (pre-existing)

- `EventSeq == 0` counts as newest when there is no `latest` entry.
- `announce` still publishes its notice alone when the task read fails.
- Hook read failures now answer 503 instead of 404. `hookclient` treats all non-200 the same, so the agent sees no change.

## Next Steps

- Open the PR for this branch. Owner: branch author. Reviewers check the 503 entry in `docs/api.md`.
- `scripts/gate.sh full` ran green after each commit group and again on the final head before push.

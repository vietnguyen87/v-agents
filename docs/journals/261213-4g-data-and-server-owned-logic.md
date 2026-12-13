# 4G data and server-owned rules: one alert round from ~1.09 MB to ~41 KB, and a version field that never changed

**Date**: 2026-12-13 16:55
**Severity**: Medium
**Component**: `internal/api` (gzip, ETag, `/inbox`, `/sessions?with_task=1`, task `actions`), `internal/notification/view.go`, `internal/task` (`Reply`, `Actions`), `internal/security/redact.go`, `apps/mobile/web/app.js`
**Status**: Merged to main (PRs #7 to #10) and deployed locally via launchd on 2026-12-13. Plan: `plans/261213-1349-4g-data-and-server-owned-logic/`

## What Happened

The phone app carried the Inbox rules, the Terminal header join, the task sheet buttons and a 15 s reply guard, and hostd sent everything uncompressed with no validator on the web files. PR1 adds gzip, a content-hash ETag, `repo_name`/`worktree_live` and a one-request Terminal tab. PR2 moves the Inbox rules into `notification.ViewItems` behind `GET /inbox`, makes a reply move the task to RUNNING under the transition lock, and widens `security.Redact`. PR3 moves the task sheet buttons and `can_reply` into hostd.

## The Brutal Truth

The rollback safety net from PR1 did nothing in its first version. The plan said "send hostd's build version in hello, as /health reports", and `/health` reports the constant `"0.1.0"`. Every rebuild sent the same string, so the app's reload never fired. The code review caught it, not a test, because the Playwright spec rewrote the version itself. `hello.version` is now `0.1.0+<hash of the embedded web files>`.

The widened `Redact` also masks code in diffs (`token = getToken()` → `token = [REDACTED]`). The user chose to keep it as built; it is documented in `docs/security.md`.

## Technical Details

Clone hostd on a `hostd backup` snapshot (37 tasks, 171 notifications, 543 events; QUEUED cancelled in the copy; agents `/usr/bin/false`; own tmux socket; deleted afterwards), gzip, headers included:

| | Before | After |
|---|---|---|
| Inbox | 193.6 KB | 19.1 KB |
| Terminal tab open | 72.3 KB, 2 requests | 6.0 KB, 1 request |
| Task detail, median | 11.4 KB | 2.7 KB |
| Web files on reload | 138 KB | ~1 KB (3 × 304) |
| Alert round | ~1.09 MB, ~5 Inbox loads | ≈ 41 KB with cached web files; 53 KB, 8 requests, 2 loads from a cold browser (Playwright) |

- Concurrent reply test: two goroutines, a fake terminal that blocks in `SendText`: one typed reply, one `ErrNotWaiting`, under `-race`.
- `scripts/gate.sh full` green on each branch (Playwright 9 → 11 → 12 specs).

## What We Tried

- First alert-round spec waited for a new reply box after the reply. It failed under parallel workers: the mock `idle` scenario exits after one reply, so the task completes. The trace's `/inbox` bodies showed `task_status: COMPLETED`; the assertion was wrong, not the app.
- A golden seed row with `event_seq 0` never appeared: the notification query filters `event_seq > since`.

## Root Cause Analysis

The version bug came from trusting a plan line about an existing field without reading where its value comes from. The diff over-masking comes from one `Redact` serving both agent prose and source code.

## Lessons Learned

- When a test sets the very value the feature depends on, check the real source of that value too.
- Read a mock scenario's end before asserting what happens after it.

## Next Steps

- No iPhone 4G before/after measurement: the user dropped it, so the numbers above come from the clone and Playwright. The Tailscale address was curled after the merge: gzip, ETag, 304 and 401 without a token all hold.
- Done after the first write-up (PR #10): `notification.Action` is now `domain.Action`; `last_replies` and the payload of waiting-for-input events are masked on the way out.
- Playwright WebKit times out on the first tab click on the dev machine, also on clean `main`; CI is green. Cause not found.

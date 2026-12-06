# Phone UX: what needs me, first

**Date**: 2026-12-06 14:00 – 18:50
**Severity**: Medium (daily usability, no security change)
**Component**: web client (`apps/mobile/web`), `GET /api/v1/tasks` (`last_replies`), `notification.Inbox.LastReplies`
**Status**: Done, deployed, checked on the iPhone with real Claude and Codex tasks

## What Happened

The phone used to lead with technical data: ID tables, event type names and paths. The user had to open screens to learn whether an agent needed them. Now:

- The Work tab has a summary band ("1 needs approval · 2 need reply").
- Cards show the agent's last reply.
- The task sheet puts approvals and the reply first, with the rest under "Technical details".
- Inbox lines are in words.
- A new task needs only instructions.

Commits: `05b9881`, `624ca65`, `b581add`, `5d74af4`, `ca01b72`. Plan: `plans/261206-1400-phone-ux-simplification/`.

## The Brutal Truth

The sandbox checks passed on the first day, and the iPhone still found five problems in ten minutes:

- The create button label wrapped onto two lines.
- A toast showed a task id that tells the user nothing.
- A reply starting with a blank line wasted one of its two lines on the card.
- A title ending in ":" showed up as "result::" in the Inbox.
- There was no way back except the tab bar.

None of these show up in mock-agent text or in a scripted check. They needed real agent output and a thumb.

## Technical Details

- **`LastReplies`:** one SQL query (newest `agent.waiting_for_input` with a non-empty `detail` per task), cut by runes to 280. A failed read only drops the field; the task list still loads.
- **Code review found two races in the sheet's live refresh:**
  - Overlapping `openTask` loads could draw an older response last. Fixed with a request counter.
  - A single "redraw later" slot was shared by all tasks, so another task's event could steal the update of the task on screen. Now the mark is set only when the event's task is the one shown.
- **Approval card:** the first two real tries showed no Approve/Reject, by design.
  - Claude ran `mkdir` without asking.
  - Codex stopped at its trust-folder screen, which only the terminal can answer.
  - A Claude `rm -rf` task did raise a structured approval and showed the card first.
- **Back swipe:**
  - The first version acted only on release, and the user said it did not feel smooth.
  - The second version moves the sheet or the tab with the finger, springs back under a third of the width, and finishes on a flick.
  - It starts only within 32 px of the left edge, so terminal and diff scrolling are untouched.
- **Deploy:** `deploy/launchd-agent.sh install` once failed with "Bootstrap failed: 5" right after `bootout`. Running `launchctl bootstrap` again fixed it. The two deploys after that went through on the first try.

## What We Tried

- Loading the Inbox repo names from `GET /tasks`. Reverted: it changed the planned query, was capped at 200 rows, and wasted the `LastReplies` work. Items of finished tasks show no repo name instead.
- A swipe that acted only on release. Replaced with the drag described above.

## Root Cause Analysis

The plan judged the screens from mock tasks, whose replies are short single lines and whose titles are hand-written. Real agents reply with structured multi-line text, and titles come from what the user typed. Every phone-only finding came from that difference.

## Lessons Learned

- For phone UI work, do a real-task pass on the iPhone before calling a phase done. The sandbox proves behavior, not feel.
- To test the approval UI, use a command the agent will really ask about (`rm -rf`). A harmless command may run without asking.
- Done keeps the worktree on purpose: Changes and Resume need it. Cleanup is manual for now; auto-archive after N days is backlog item X.

## Next Steps

- Roadmap item X (auto-archive Done tasks): the user decides the default N, whether FAILED and CANCELLED tasks are included, and whether the phone shows "archived automatically".
- Optional: add a wait between `bootout` and `bootstrap` in `deploy/launchd-agent.sh`.

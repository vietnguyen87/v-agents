# Agent questions as buttons: the terminal was answering all along

**Date**: 2026-12-06 22:25 – 23:40
**Severity**: Medium (task stuck on every agent question; phone could report a decision as delivered when nothing happened)
**Component**: `approval`, `task` (hooks), `hookclient`, `/api/v1/approvals/:id/answer`, Inbox, web app question card, config
**Status**: Implemented and tested (unit, race, e2e self-test, real Claude Code 2.1.334 against a mock API); not deployed to launchd

## What Happened

Roadmap #V. A spike showed that the `PermissionRequest` hook can answer Claude's `AskUserQuestion`: `allow` with `updatedInput {questions, answers}`. Docs: hooks.md. Verified on the installed 2.1.334 by pointing the real binary at a local mock Messages API, so no account was used. The phone now shows a question card, inline in the Inbox and in the task sheet (select + Send), and `POST /approvals/:id/answer` delivers the answers. Plan: `plans/261206-2255-agent-questions-as-buttons/`.

## The Brutal Truth

The bigger find was not the answer path. Claude shows its own prompt **while** the hook waits, and the first answer wins. Our package comment said the opposite. As a result, every approval answered in the terminal stayed pending in hostd until the timeout, and a phone tap then reported "delivered" for a decision Claude had already ignored. This affected all approvals, not just questions.

I also introduced a trust-boundary bug myself and only the reviewer caught it: `Target` used a `questions` field for any tool, so an MCP call could carry decoy questions, hide `DROP TABLE`, and come out risk low with a one-tap Approve.

## Technical Details

- Terminal Yes leads to a `PostToolUse` with the same `tool_input`, which closes the oldest matching pending request as `answered`. Its waiter gets `Settled`, so the hook prints nothing.
- On terminal No or Esc, Claude SIGTERMs the hook. `HandleHook` now takes the request context, and a dropped connection closes the request. An interactive Claude task then moves to WAITING_FOR_INPUT; other providers are unverified and keep their status.
- An `allow` without `updatedInput` is ignored for AskUserQuestion, so plain Approve is refused (409). A missing answer is dropped silently by Claude, so hostd requires all of them, keyed by exact question text.
- The questions echoed back come from the live hook payload, because the stored copy may be cut at 8,000 bytes.
- Review fixes: `TargetFor(action, input)` (questions only for AskUserQuestion); `approvals.timeout_seconds ≤ 7000`, because the hook client waits 2 h and must outlast it; `CancelForTask` closes a channel only when it won the update (a pre-existing panic window); the JS checks the question shape and keys answers from the parsed request, not a DOM attribute.

## What We Tried

- A static grep of the 400 MB binary was useless, because the JS is compiled to bytecode. Running the real binary against a mock was cheap and conclusive.
- Mock pitfalls:
  - Claude merges a new prompt into the same user message as the last `tool_result`.
  - Claude Code sends background requests of its own; a mock that answers every request with a tool call loops (1,421 requests).

## Root Cause Analysis

The approval design assumed the hook runs *before* Claude's prompt appears. That was never re-checked against the installed version.

## Lessons Learned

- Check the ordering claims in comments against the running binary before building on them.
- Any field of a model-controlled tool input that changes what the user reviews must be gated on the tool name.
- A mock API must answer only the main turn: key on the last content block, and never answer background requests with tool calls.

## Next Steps

- Deploy to launchd when no task is running (ask the user first), then check on the phone: a real AskUserQuestion answered from the Inbox; one answered in the terminal closes the Inbox item.
- Codex: confirm whether it kills the hook on a terminal answer before extending the status change to it.

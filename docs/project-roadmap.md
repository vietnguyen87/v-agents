# Project roadmap

Last updated: 2026-12-30. Open and parked items, in the order to do them. Acceptance status against
the spec lives in [product-requirements.md](product-requirements.md); finished items, the earlier
sequencing and the Orca and Pygg Sync reviews are in [project-roadmap-done.md](project-roadmap-done.md).

## What exists today

| Area | State |
|---|---|
| `hostd` daemon: YAML config, SQLite (WAL) + migrations, backup/restore | working, tested |
| Token auth (hashed, rotate, revoke, lockout), audit log, secret redaction, no public exposure | working, tested |
| Tasks: 8-state lifecycle, queue, cancel, resume, archive; tmux sessions survive client and daemon restarts; worktree isolation, local files copied into worktrees, worktree removal on archive with confirmation | working, tested |
| Claude Code adapter: hooks → status, phone approvals, tokens + cost | verified with real Claude Code |
| Codex CLI adapter: hooks via `-c` → status, phone approvals (interactive only), resume, tokens (headless only) | verified with codex-cli 0.172.0; one-time hook trust ([install](install.md#codex-cli-optional)) |
| Web app (phone-first), five tabs: Work, Terminal, Resources, Chat (EN/VI commands), Inbox (Approve / Reject / Open terminal / Mark done) | working, tested |
| Terminal tab streams the screen over a WebSocket (only changed lines, every 250 ms) instead of polling once a second; polling stays as the fallback ([plan](../plans/261213-1115-terminal-live-stream/plan.md)) | browser suite and unit tests; not yet checked on the iPhone |
| Phone UX: "needs you" summary band, agent's last reply on Work cards, task sheet that puts approvals and the reply first (technical data under "Technical details"), Inbox lines in words, a task's earlier replies folded under its newest one (2026-12-13), title made from the instructions, back swipe from the left edge | checked on the iPhone with real Claude and Codex tasks 2026-12-06 ([plan](../plans/261206-1400-phone-ux-simplification/plan.md)); reply folding checked in the browser suite only |
| Mobile data and server-owned rules: gzip for JSON and web files, content-hash ETag (304 on reload), app reloads itself on a new hostd build; hostd serves the Inbox ready to show (`GET /inbox`: filters, folding, card buttons), task sheet buttons and `can_reply`, repo names, Terminal header in one request; a reply moves the task to RUNNING so a second reply is refused; wider secret masking ([plan](../plans/261213-1349-4g-data-and-server-owned-logic/plan.md)) | browser suite and unit tests (alert round 8 requests, ~53 KB from a cold start); measured on a clone of the live database 2026-12-13 (Inbox 193.6 → 19.1 KB, Terminal open 72.3 → 6.0 KB, alert round ≈ 41 KB with cached web files); deployed 2026-12-13 (local check of gzip, ETag, 304); no iPhone 4G before/after measurement taken |
| Readable task diff: line numbers, no git header, no inner scroll box, lock and generated files folded, "Next file"; each file diff read is audited as `task.diff_view` ([plan](../plans/261213-2057-readable-diff-and-view-log/plan.md)) | browser suite (`changes`) and unit tests; not yet checked on the iPhone |
| Web Push alerts to the phone while the app is closed (#T) | working; checked on the iPhone and desktop Chrome 2026-12-05 |
| Alerts to a chat webhook ("Waiting for your input", "Needs your approval"), fallback when push reaches no phone | verified with a real Teams flow |
| Connection profiles: LAN, FortiClient VPN, Tailscale, SSH tunnel | Tailscale (`tailscale serve`) verified from an iPhone on Wi-Fi and 4G; SSH tunnel is the fallback; LAN and FortiClient not tested from a phone |

## Backlog

Items are grouped by the order to do them in (reviewed 2026-12-02). Numbers 1–11 are the
original backlog ids, letters A–G were added in that review and H during the phone checks;
I–M were added on 2026-12-03 after comparing with Orca (see
[Reference: Orca review](project-roadmap-done.md#reference-orca-review-2026-12-03)); N–S were added on 2026-12-05
after a second Orca review ([follow-up](project-roadmap-done.md#follow-up-2026-12-05)); V and W were added on 2026-12-06
after reviewing Pygg Sync ([Reference: Pygg Sync review](project-roadmap-done.md#reference-pygg-sync-review-2026-12-06));
X was added on 2026-12-06 after checking why Done tasks keep their worktrees.
Y was added on 2026-12-07 after reviewing the daily phone workflow.
Z was added on 2026-12-27 after reviewing multi-agent patterns.
12 was added on 2026-12-31, the letters being used up.
All ids stay stable when items move. Items 1, 3, 5, 7, B, D, E, H, I, K, C, N and Y are done; items 10 and 11 are closed. Done items are in [project-roadmap-done.md](project-roadmap-done.md).

### Stage 2 — answer an agent from the phone in one step

- **#W "Always allow" for the rest of a task (added 2026-12-06; parked until usage shows the
 need, user decision 2026-12-06).** Each
 approval today is one decision, so a task that runs `npm test` ten times asks ten times.
 Add "Always allow in this task" to approvals whose command can be matched safely; the rule
 lives in memory and ends with the task. Copy the matcher rules from Pygg Sync's
 `native/agent/src/rules.rs`: the command's first word plus its subcommand (`git status`,
 `npm test`); `npm run` / `cargo run` must name the script too; never for compound or
 redirected commands, cut or masked commands, deletes, ownership or privilege changes,
 inline interpreters (`python -c`, `node -e`), installs or `git config`; file edits only
 inside the task's worktree and never for agent settings, hooks, keys, `.git` or secrets.
  - Why parked (hostd database, 2026-11-29 to 2026-12-06): 3 shell approvals in 8 days, three
  different commands, none repeated, so the rule would have saved 0 taps. One was
  `git -C …` (high risk, never covered by a rule) and one started with an environment
  assignment (`GOCACHE=… go test`), which the matcher would likely refuse. Approvals are rare
  because the user's Claude runs in auto mode (see #3). It would still add an exception to
  the decision that every approval reaches the phone.
  - Revisit when a week has **at least 5 shell approvals and one command repeated at least 3
  times**. Check (read-only):
  `sqlite3 -readonly ~/.personal-ai-workspace/data/workspace.db "SELECT substr(target, 1, instr(target || ' ', ' ') - 1) AS cmd, count(*) AS n FROM approval_requests WHERE action = 'Bash' AND created_at >= datetime('now','-7 days') GROUP BY cmd ORDER BY n DESC;"`
  (first word only, a superset of the matcher's prefix).
  - A project-wide rule kept on disk (Pygg Sync MACs that file so an agent cannot add a rule
  by writing it) stays out of scope until the per-task rule has been used.

### Stage 3 — worktree lifecycle

- **#C follow-ups (open).** #C is done ([done list](project-roadmap-done.md#stage-3--worktree-lifecycle)); two
 notes from it are still open:
  - **Open, deferred:** a `worktree add` killed by its 2-minute git timeout can leave an
  `agent/<id>` branch the database does not know; a re-launch then fails with "branch already
  exists" until that branch is deleted by hand.
  - **Lock note (accepted 2026-12-03):** worktree creation, restore and the include copy run
  while the task manager's lock is held. Measure on `repo-a`; revisit if status updates
  stall.

### Stage 4 — choose where a task starts and review it from the phone

- **#J Annotate the diff and send it to the agent (added 2026-12-03).** Extends item B: add a
 note to a changed line or file in the task's Changes section, then send all notes as one
 prompt (`path:line — note`) through `SendInput` to the task's session. Orca has this on
 desktop only; its phone app can only add pull-request review comments, so this is where
 the app does more than Orca from the phone.
  - **Revisit when** (agreed 2026-12-13): over 14 days, at least 5 file diff views per week
  **and** at least 2 replies to agents that name a file or line. Diff views are counted in
  `audit_logs` (`select count(*) from audit_logs where action='task.diff_view' and created_at > datetime('now','-14 days');`);
  replies are counted in the agent transcripts, since audit keeps no reply text. On
  2026-12-13, 0 of 24 follow-up messages in hostd task transcripts named a file or line.
  The line numbers of the readable diff are the starting point when it is built.
  - **Deferred again (user, 2026-12-20).** Measured that day: diff views have only been
  logged since 2026-12-19 15:55, so the 14-day window is not there yet. The 24 views came
  from 9 tasks, 18 on the Mac browser and 6 on the iPhone; on none of the 9 tasks was a reply
  or terminal input sent after the diff was viewed (each was marked done). 2 of 13 follow-up
  messages in 28 task transcripts named a file or line, both on one task, both sent from the
  Mac, one of them a pasted review. Reviews happen on the Mac, where the IDE and GitHub are.
  Revisit on 2027-01-02 with the views and replies counted **from the iPhone only** (audit
  `actor`): at least 5 iPhone diff views per week **and** at least 2 iPhone replies naming a
  file or line sent after that task's diff was viewed. A clickable mockup (line tap, file note,
  notes list, "Send notes" filling the reply box) is at
  claude.ai/artifact/JL65HAwTyZn9pLHyitNJhr; open points from it: a multi-line reply box once
  filled, diff rows too short to tap reliably (16 px today), a note count on file rows. The
  notes go to the agent only; posting them to the pull request is a separate idea (see #O
  for the other direction).

### Stage 5 — stalled tasks and plan limits

- **#A Detect stalled tasks (extends item 1; absorbs items 6 and 7).** When a RUNNING task has
 had no hook for N minutes, read its tmux screen (`Tmux.Capture`) and match known patterns:
 429 / rate limit, expired login, provider error screens, and the startup screens item 1
 already covers. A match creates an Inbox item and a webhook alert. For Claude and Codex.
  - The new patterns alert only and **do not change task state**: they are hints, not facts.
  The startup screens from item 1 keep moving the task to WAITING_FOR_APPROVAL because they
  always block the agent.
  - Record in the PRD that this is a narrow exception to decision 3 ("hooks, not screen
  scraping"): the screen only raises alerts, hooks still decide state.
  - Item 6 (stale WAITING_FOR_APPROVAL after an expired phone approval when the user then
  denies Codex's own prompt; Codex has no Notification hook to clear it) is mostly resolved
  by re-checking the screen; close it here.
  - Starting value for N: 5 minutes, the default heartbeat in Orca's orchestration; make it
  configurable.
  - Rate-limit reset time (added 2026-12-06): Claude ends a limited turn with text like
  `Claude AI usage limit reached|<epoch>`; Pygg Sync parses the epoch, puts the task back at
  the head of its queue and resumes the queue at that time. Here: show the reset time in the
  alert, and hold QUEUED tasks until it passes instead of starting them into the limit.
  Sending "continue" to the limited task at the reset time stays manual (a hint, not a fact).
  Lowest priority inside A: no limit was hit up to 2026-12-06 (see the evidence under L).
  - **Done 2026-12-20:** the quiet task alert ([done list](project-roadmap-done.md#stage-5--stalled-tasks-and-plan-limits)).
  - **Claude reports these errors by hook (spike 2026-12-25).** Claude Code 2.1.334 has a
  `StopFailure` hook. Checked against a local stub API: a 401 sends
  `"error": "authentication_failed"`, a 429 sends `"error": "rate_limit"` (after 11 retries in
  about 3 minutes), both with the error text in `last_assistant_message`, **no reset time
  field**, and **no `Stop` afterwards**, so the task stays RUNNING and only the quiet alert
  fires. hostd now registers the hook and records it as `agent.stop_failure` (no alert, no
  state change). A real plan limit (not the stub's server-side 429) was not reproduced.
  - **Still open in A:** for Claude, turn `agent.stop_failure` into an alert with the reason
  (and move the task to WAITING_FOR_INPUT) instead of reading the screen, so the PRD
  exception is not needed for Claude. Revisit when the first `agent.stop_failure` events
  arrive: `sqlite3 -readonly ~/.personal-ai-workspace/data/workspace.db "SELECT created_at, json_extract(payload,'$.raw') FROM events WHERE type='agent.stop_failure';"`.
  The reset time and holding QUEUED tasks wait for a real plan limit, to see whether its text
  carries the time. Codex has no such hook: screen matching for Codex, closing item 6 and the
  PRD note only if a Codex task gets stuck.

### Parked from Stage 6 (stage closed 2026-12-21)

The stage's goal and done items are in the [done list](project-roadmap-done.md#stage-6--operations-and-token-safety-closed-2026-12-21-user).

- **Security findings S6–S9: parked 2026-12-21 (user).** Each one needs an attacker already
 running code as the user, who could then edit the agents' settings directly. Evidence in
 hostd's database (2026-11-29 to 2026-12-21): Codex hooks were untrusted at launch in 3 of 15
 Codex tasks (about 8 s, 15 min and 54 s until the task ran again), the window S6 needs; 0 of
 55 stored provider session ids are not a UUID or empty; 0 of 230 notifications, 16 approvals
 and 909 events match the secret patterns `Redact` misses (S8). Revisit when someone else's
 device or account can reach hostd, agents run on repositories the user does not trust, or
 (S8) a secret is first seen in the Inbox, a push or the chat webhook.
- **#F Protect the token without a native app. Parked 2026-12-21 (user).** Per-device tokens
 with expiry or sliding expiry, plus "sign out other devices". Covers most of the reason for
 item 8. Per-device tokens and immediate revoke already exist, and only 2 devices are active.
 Revisit when a third device is added, a device is lost, or `hostd token list` shows a token
 the user does not recognise.
- **Setup diagnostics (conditional, parked 2026-12-21).** Add `hostd doctor` and guided
  connection checks if initial phone pairing or reconnect problems recur (2 or more). Check
  host readiness, connectivity and authentication, provider hooks, and actual push delivery to
  the phone. Reuse the existing self-test checks where applicable.
- **Open the app while hostd is down (parked 2026-12-21).** Needs the user to drop the decision
  that the service worker caches nothing; revisit only if the proxy's error page is hit often.

### Stage 7 — larger or conditional

- **#2 Adopt Claude/Codex sessions started outside hostd.** Sessions launched directly in a
 terminal are invisible to the app; the workaround is to always start them through hostd.
 Hooks are registered at launch, so a likely approach is to list the provider's recent
  sessions and resume by provider session id. Start with a time-boxed Claude Code spike:
  list recent sessions, show the working directory, and require confirmation before
  resuming in an allowed folder. Verify how to avoid running a second turn while the
  original session is active and how to show whether the session uses a task worktree.
  - Pygg Sync (2026-12-06) shows both halves work: it installs observe-only hooks in the
  user's global `~/.claude/settings.json` (install and uninstall touch only its own entries,
  and the hook always exits 0), and continues a session started on the PC with
  `claude -p --resume <session id>` in that session's folder, only when the folder is
  allowed. Here the global hook would have to be fail-open in every case (hostd stopped,
  binary moved) because it runs in sessions hostd did not start.
  - Spike done 2026-12-07 ([report](../plans/reports/spike-261207-2323-adopt-outside-claude-sessions-report.md),
  Claude Code 2.1.334). Need measured: in 8 days, 18 sessions started by hostd and 28 outside
  it inside `allowed_repository_paths`, but 19 of the 28 are the `local.viet-brain.auto-review`
  launchd job (`claude -p`, one prompt, entrypoint `sdk-cli`), so only 8 are interactive work
  (4 `/cook`, 2 `/viet-review`, 1 brainstorm, 1 code question; 1 was empty). Resuming an open session under its own id is not refused
  and silently splits the conversation, so adoption always uses
  `--resume <id> --fork-session --session-id <hostd id>`; the task's hooks fire with hostd's id.
  Listing reads transcripts (`~/.claude/projects`) and the open-process registry
  (`~/.claude/sessions/<pid>.json`, pid + `procStart` for liveness), so no global hook is
  needed. Codex not tested. Parked 2026-12-08 (trigger under "Suggested order").
- **#8** Native Flutter app: OS keychain for the token (the web app keeps it in local storage) and a
 built-in SSH terminal. Low priority; item F is the cheaper answer to the token concern.
- **#9** GitLab commands (pending_merge_requests, check_mr, review_mr, approve_mr, merge_mr) and the
 `merge_request.updated` event source. Only if reviewing MRs from this app is actually
 wanted; otherwise drop (other tools already cover it).
- **#M Start a task from a Jira issue or GitLab issue/MR (added 2026-12-03).** Paste a Jira
 key/URL or GitLab issue/MR link when creating a task; the title and description are
 pre-filled and the task keeps the link. Orca does this for Jira, GitLab, GitHub and Linear.
 Only when copying ticket text into new tasks becomes a frequent chore.
- **#O Send MR review comments or a failed pipeline back to the agent (added 2026-12-05).**
 After an agent opens a GitLab MR, the remaining work is usually reviewer comments or a red
 pipeline, which the user copies into the task by hand today. One button sends them to the
 task's session and the task runs again. Needs a GitLab token, so it goes with item 9; only
 when MRs are handed to agents often.
- **#P Scheduled prompts (added 2026-12-05).** Run a saved prompt on a schedule (nightly flaky
 test sweep, weekly dependency update) as a normal task, so results, approvals and alerts
 use the Inbox and the phone. cron + `claude -p` already covers the bare run; worth it only
 when such jobs need approvals or a review from the phone.
- **#S Same task with the other agent (added 2026-12-05; needs R).** A "Duplicate with
 Claude/Codex" action creates a copy of a task with the same prompt and the same base commit
 in its own worktree, to compare two independent fixes for a hard bug. Costs twice the plan
 limit and twice the diffs to review, so it is for hard bugs only. Until then, creating two
 tasks with the same prompt does the same by hand.
- **#Z Multi-agent inside one task (added 2026-12-27).** hostd does not orchestrate tasks:
 fan-out happens through the agent's own subagents, and hostd measures it.
  - Done 2026-12-30: per-task usage includes Claude's subagent transcripts. Before, the one
  task that used a subagent (1 of 38 Claude tasks) had 18% of its output tokens missed.
  Real check 2026-12-30 (Claude Code 2.1.334): a task that ran one background subagent
  recorded 3,029 output tokens, equal row for row to a recount of its files, and 1,556 of
  them came from the subagent. A finished task without subagents still equals its recount.
  Seen on the way: Claude Code writes a turn's last message just after the `Stop` hook, so
  that message (and subagent work still running) shows on the next `Stop` or at
  `SessionEnd`.
  - Open: a pilot on 3–5 past cross-repo changes (case 1…n): one agent vs one subagent per
  repo, each arm twice, scored against what history shows changed. Adopt: an affected repo
  found only by fan-out in at least 2 cases with no more false alarms. Adopt for speed: the
  same repos found at least 30% faster for no more than 2× the tokens. Otherwise drop.
  Parent/child tasks and a fan-out form option wait for that result.
- **#12 Agents run reported checks as their own command (added 2026-12-31).**
  ([plan](../plans/261231-2102-checks-run-as-own-command/plan.md)) A finished task should come
  with a check result, but a check piped into `tail` exits with `tail`'s status, so hostd
  records `unknown`. The task prompt now asks the agent to run each check it reports unpiped
  and unchained, with long output sent to a temporary file outside the repository.
  - Baseline (hostd database, 2026-12-07 to 2026-12-31): the newest check row is `pass` or
  `fail` on 7 of 19 completed coding tasks. Of 90 `unknown` Claude rows, 61 were piped.
  - Real check 2026-12-31 (Claude Code 2.1.334, sandbox hostd): two coding tasks, one of them
  with `scripts/gate.sh fast`, both ended with a `pass` that is not stale, no output file in the
  diff and the hand-off first. An early exploratory run was still chained and is `unknown`.
  - Trial 2027-01-04 → 2027-01-17. Keep the sentence if the newest check row is `pass` or
  `fail` on at least 2/3 of completed coding tasks; with fewer than 9 such tasks, extend 14
  days once. If it fails and most unknown rows are still piped, plan for hostd to run the
  repository's verify command when the agent stops. The other cases are fixed in the plan.

### Closed (won't do)

- **#10** Bubble Tea desktop TUI: tmux and the web app already cover the desktop.
- **#11** Task progress percentage and interactive-session cost: no provider reports either
  (Claude reports cost only for headless runs; Codex reports none), so any number would be
  made up.

## Known issues outside this project

- The user's Codex `notify` setting points to an mcp_agent_mail `notify_wrapper.sh` that fails
with "No such file or directory" (seen in Codex logs on 2026-12-01).

## Suggested order

**Daily phone workflow (2026-12-07).** Do #Y next (done 2026-12-07), then the Claude Code spike for #2.
Move #2 ahead if most sessions begin in an IDE or terminal and are missing from the phone.
The spike (done 2026-12-07) found 8 interactive sessions outside hostd in allowed folders vs 18
hostd tasks in 8 days (the other 19 outside sessions are the auto-review launchd job), so the
"most sessions" condition does not hold. **#2 parked (user, 2026-12-08).** Revisit when
interactive sessions outside hostd in allowed folders (entrypoint not `sdk-cli`) outnumber hostd
tasks over 8 days, or when a long `/cook` session started in the IDE gets stuck waiting while
the user is away. The spike report and the mockups (claude.ai/artifact/ANmjHtmxJ3eKK1t8BNGeNZ)
are ready for that.
Prioritize setup diagnostics when pairing or reconnect problems repeatedly block use.
Use the current Go host and PWA for these items.
Earlier sequencing and the reasons for it: [project-roadmap-done.md](project-roadmap-done.md#sequencing-history).

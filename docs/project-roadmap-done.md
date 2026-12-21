# Project roadmap: done items and history

Last updated: 2026-12-21. Finished items from [project-roadmap.md](project-roadmap.md), moved here
on 2026-12-21 to keep the working backlog short, with the earlier sequencing and the Orca and
Pygg Sync reviews. Item ids are the same in both files; open and parked items stay in the roadmap.

## Done by stage

### Stage 1 — this week

- ~~**#7 Codex folder trust in worktrees: verify only.**~~ **Done 2026-12-03, no code change.**
 Both agents ask **once per repository**, not per worktree: the trust given in a worktree is
 stored on the main repository path (`~/.claude.json`, `~/.codex/config.toml`), and the next
 worktree task of that repository does not ask. The first ask is surfaced by the
 startup-screen check (item 1) within seconds.
  - Codex also asked "Hooks need review" again once, because the hook command now points at
  the launchd copy of hostd (`~/.personal-ai-workspace/bin/hostd`); expected after a path
  change.
  - Codex runs interactive sessions with `--no-alt-screen` and Claude with
  `CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=1`, so the Terminal tab keeps the whole history
  (checked on the phone 2026-12-03).
- ~~**#H Resume after a declined Claude trust prompt fails.**~~ **Done 2026-12-02.** Found
 on the phone: Enter on Claude's workspace-trust screen picks the preselected "No, exit",
 Claude exits (code 1) before any conversation exists, and Resume then failed with "No
 conversation found with session ID" because hostd stored the `--session-id` it assigned
 at launch. Now a new session's id is stored only when the agent's first hook (or the
 headless log) reports it; Resume without one starts the task again in a new session
 (button "Restart"). Same path covers Codex tasks that never sent a hook (it used to
 refuse). Tasks recorded before the fix keep their unconfirmed id.
- **Mark done (added 2026-12-02, user request).** A task WAITING_FOR_INPUT can be marked
 done: it becomes COMPLETED ("marked done by user") and its session is closed like a
 cancel, so finished work is told apart from abandoned (CANCELLED) work. No alert is
 sent for it. `POST /tasks/{id}/complete`, button "Mark done" in the task sheet. Both
 covered by the `restart_and_done` self-test step.
- ~~**#3 Real-device checks.**~~ **Done 2026-12-02.**
  - Host side (rebuilt hostd, real codex-cli 0.172.0, driven through the public API, real
  Teams webhook): folder-trust and hook-trust screens → WAITING_FOR_APPROVAL + Inbox +
  alert; structured approval of `touch hook-check.txt` approved → file created; Stop →
  "Waiting for your input"; next prompt typed → RUNNING → waiting again. 5 alerts posted,
  none dropped.
  - iPhone (web app, a named profile over Tailscale, Wi-Fi and 4G): created Codex and
  Claude tasks; real Claude workspace-trust screen detected at launch → Inbox + alert,
  answered with ↓ Enter from the Terminal keys; typed prompts reached the agent (RUNNING →
  WAITING_FOR_INPUT each time); Teams alerts shown on the iPhone; resume used (see #H).
  - Not exercised from the phone: the Approve / Reject buttons. With the user's Claude in
  auto mode and Codex in a trusted folder, neither agent asked for a permission during the
  run. The approval path itself was verified on the host side; the user chose not to force
  `claude_permission_mode: manual` just for this.
  - Route: **Tailscale** via `tailscale serve --bg 8090` (tailnet only, not Funnel). hostd
  stays on `127.0.0.1:8090`; Tailscale terminates HTTPS and renews the certificate.
  Binding hostd to the Tailscale IP was tried first and dropped: the macOS application
  firewall (stealth mode) silently blocks the self-built, ad-hoc-signed hostd, and allowing
  it needs admin rights again after every rebuild. Machine renamed to `v-agents` (serve
  re-created for the new name). SSH tunnel stays the fallback route.
  - Seen during the run: when hostd stopped, `tailscale serve` answered 502 and the Home
  Screen app showed a blank page. That is item G (hostd not supervised).
  - A Home Screen web app on iOS has its own storage, separate from Safari: the profile and
  token must be entered again inside it.

### Stage 2 — answer an agent from the phone in one step

The daily loop: an alert arrives, the user reads what the agent said and replies, without
the Terminal tab. On the iPhone the Terminal keys were slow and error-prone (item H came from
a wrong Enter). Orca's phone app already does this ("Needs you" list, short replies, preview
of the agent's latest response); D, E and I are built and tested together.

- ~~**#I Show the agent's last message (added 2026-12-03).**~~ **Done 2026-12-03.** The Stop
 hook payload carries `last_assistant_message` for both providers (Claude Code 2.1.334,
 interactive and headless; Codex 0.173.0), so no transcript is read. It is redacted, cut to
 4,000 characters, stored as the notification's `detail` and shown in the Inbox as plain
 text. Alerts carry a 280-character excerpt only with `notifications.include_excerpt` (off
 by default).
- ~~**#D Quick reply from the Inbox.**~~ **Done 2026-12-03.** `POST /api/v1/tasks/{id}/reply`
 types one line + Enter only while the task is still waiting (409 otherwise); the Inbox has
 the chips "Continue", "Yes, go ahead", "Run the tests" and a free-text field. **The chips were
 removed from the app on 2026-12-20:** no audited reply had their length, and "Run the tests"
 was easily mistaken for "Run check". The reply box is the text field and Send; the API is
 unchanged.
- ~~**#E Direct link in webhook alerts.**~~ **Done 2026-12-03.** With `notifications.app_url`
 set, every alert links to `<app_url>/#tab=inbox&task=<id>` (ids only); the web app opens the
 Inbox at that task's newest item. The Teams flow message must include `url` (see
 [connectivity.md](connectivity.md)).
- **Checked on the iPhone 2026-12-03** (Tailscale serve, Teams alerts): Codex and Claude
 interactive tasks: alert → link → Inbox item with the real last message → reply from the
 Inbox (`task.reply` in the audit log) → agent continued → waiting again with its new reply.
 Found and fixed on the way: the Home Screen app kept the previous `app.js` after a rebuild
 (embedded files had no cache validator; web files are now sent with `Cache-Control:  no-cache`), and a link tapped in Teams opens Safari or Teams' browser, not the Home Screen
 app.
- **#T Web Push alerts to the phone (added 2026-12-05).** **Done 2026-12-05.** Alerts go to every
 subscribed phone through Web Push, and the Teams webhook is used only when no phone got the
 alert. Set up in [install](install.md#phone-alerts-optional); design and decisions in the
 [plan](../plans/261205-1613-web-push/plan.md).
  - Checked on the iPhone 2026-12-05 (Home Screen app over `tailscale serve`, live host):
  Apple accepted the https subject (app URL); waiting-for-input alerts arrived with the app
  closed and the phone locked; a tap from a cold start opened the Inbox at the task; a second
  alert for the same task replaced the first and still sounded; the badge showed the unread
  Inbox count and cleared after Read all; Teams received nothing while push worked; a
  revoked throwaway token's subscription got no push and was deleted at the next send.
  - **iOS shows no notification while the Home Screen app is open** (Send test and an alert
  sent with the app on screen were accepted by Apple and not shown). The in-app toast covers
  that case; Send test says so on iOS.
  - Delivery over 4G checked on the iPhone 2026-12-05 (Wi-Fi off, alert shown). Not checked on
  the device: Turn off on the phone followed by an alert going to Teams (covered by unit tests).
- ~~**#U Mark done from the Inbox (added 2026-12-05).**~~ **Done 2026-12-05.** An interactive task stays
 `WAITING_FOR_INPUT` after the agent's turn, even when its hand-off (#Q) says `State: done`
 and the user replied "OK, done": only "Mark done" (`POST /api/v1/tasks/{id}/complete`)
 closes the session and makes it `COMPLETED`, and that button is only on the task screen.
 Add "Mark done" to the `agent.waiting_for_input` Inbox item's actions
 (`internal/notification/inbox.go`) so the user decides from the item they just read.
 Never complete a task from the agent's `State:` (the app does not parse the hand-off, and
 completing closes the session).
  - Built: the waiting-for-input item carries "Mark done", shown only on the newest item of a
  task still waiting (same rule as the reply box), with the task screen's confirmation; no
  API change. Items stored before the change keep their old actions. Plan:
  [plans/261205-2116-inbox-mark-done](../plans/261205-2116-inbox-mark-done/plan.md).
  - Checked on the iPhone 2026-12-05: replied to a waiting Claude task, the new item showed
  Mark done, Cancel changed nothing, OK made the task COMPLETED ("marked done by user",
  `task.complete` from the phone in the audit log).
- **Inbox unread count follows what the user has seen: done 2026-12-05 (user report).** Reads
 were per item, so "Open task" cleared only the tapped item, and every task start added an
 unread `agent.started` item nobody acts on; the count and the iOS badge stayed above 0 until
 "Read all". Now opening a task marks all of its items read
 (`POST /api/v1/notifications/read-all?task_id=`), and start items are stored already read.
 Existing items were not backfilled. Checked on the iPhone: opening a Codex task from Work
 took the count from 6 to 4 (its two items read together).

- **#V Agent questions as buttons (added 2026-12-06).** **Done: built 2026-12-06, deployed 2026-12-09 (`26a8686`); the phone check was waived by the user (covered by the browser suite and the `RealClaude` test).** `RealClaude` has
 real Claude Code ask through `AskUserQuestion` and receive the answer sent to
 `/approvals/{id}/answer` ([testing](testing.md#real-claude-code-opt-in-uses-your-claude-account)). When Claude asks the user to choose
 (`AskUserQuestion`), the interactive session shows a menu that today can only be answered
 with the arrow keys and Enter in the Terminal tab, the same kind of screen where a wrong
 Enter caused item H. Send the question and its options to the Inbox (and the alert) and
 answer with one tap. Pygg Sync does this ("questions as cards") but its docs do not say
 how, so start with a time-boxed spike: can the `PermissionRequest` hook's output carry the
 chosen answer (an updated input)? If no hook can answer it, fall back to sending the
 option's key presses to the tmux session, only while the same question is still on screen.
 Claude only; Codex has no equivalent in the hooks hostd uses.
  - Evidence (hostd database, 2026-11-29 to 2026-12-06, 22 tasks): both `AskUserQuestion`
  requests ever recorded **expired unanswered** (2 of 2, one task, 2026-12-03), so the task
  waited until the user reached the Mac. In the same period 7 folder/hook trust screens were
  answered with Terminal keys, and the audit log has 68 `terminal.input` against 9
  `task.reply`.
  - Half of the spike is already answered by that data: the question reaches hostd today as a
  `PermissionRequest` with `action = AskUserQuestion` and the questions and options in
  `tool_input`; only the answering side is unknown.
  - Spike done (2026-12-06, Claude Code 2.1.334, mock API, no account used): **yes, the hook
  can answer.** Return `allow` with `updatedInput = {questions, answers}`; `answers` maps each
  question's text to the chosen label, multi-select labels are joined with ", ", and free text
  is accepted. No tmux fallback is needed. Found along the way: Claude's menu shows in the
  terminal while the hook waits and a terminal answer wins; the hook is not stopped then, so
  the approval stays pending until timeout unless `PostToolUse` closes it; plain `allow` (the
  phone's Approve today) is ignored, yet hostd records it as delivered; a missing answer is
  dropped silently. Plan: answer endpoint + question card on the phone, plain Approve refused
  for questions, both phone and terminal answers end `answered` (user decision 2026-12-06),
  ~1–1.5 days. Details:
  [spike report](../plans/reports/spike-261206-2227-agent-questions-as-buttons-report.md).
  - Built (2026-12-06, [plan](../plans/261206-2255-agent-questions-as-buttons/plan.md)): a question
  card inline in the Inbox and in the task sheet (select + Send, multi-select, own text),
  `POST /api/v1/approvals/{id}/answer`, and plain Approve refused for questions. Any approval answered in
  the agent's terminal prompt now closes as `answered` right away (`PostToolUse`, or the hook
  going away after No/Esc) instead of staying open until the timeout. Checked with the self-test
  step `question` and with real Claude Code 2.1.334 against a mock API in a sandbox hostd.
  - Closed without a phone check: see the Done note above (2026-12-09).

### Stage 3 — worktree lifecycle

- ~~**#K Copy ignored local files into new worktrees (added 2026-12-03).**~~ **Done 2026-12-03.**
 A worktree had none of the repository's gitignored
 local files (`.env`, local config), so builds failed or the agent invented config. The main
 checkout's `.worktreeinclude` lists literal paths (files or directories, gitignored only);
 they are copied when a worktree is created and again when Resume recreates it. Problems
 never block the launch: one Inbox warning and one webhook alert. Usage:
 [install](install.md#local-files-in-worktrees).
  - Checked: `go test ./...`; `hostd --self-test` 12/12, including `worktree_lifecycle`; unit
  tests on temp git repositories for the copy rules and caps.
  - Real check 2026-12-03 on `repo-a` (Claude task): its `.worktreeinclude` (CLAUDE.md,
  AGENTS.md, `.env.local.debug`, `.claude/settings.local.json`) copied 4 files and the agent
  followed the repository's CLAUDE.md. `.worktreeinclude` is in `~/.gitignore_global` so it
  is never committed to a team repository; hostd reads it either way.
- ~~**#C Clean up worktrees.**~~ **Done 2026-12-03.** Archive removes a finished task's worktree when that deletes nothing, or when the
 user confirms the exact list of ignored files it would delete (`loss_hash`). Otherwise the
 worktree is kept and the Inbox says why; "Remove worktree" retries on a finished task. The
 `agent/<id>` branch is deleted only when it holds no commits beyond the task's start. Nothing
 is moved, `--force` is never used, and Resume recreates a removed worktree. API:
 [api.md](api.md#worktree-removal). Design and the Orca comparison:
 [plan](../plans/261203-1723-worktree-lifecycle/plan.md#reference-orca-worktrees-read-2026-12-03).
  - Checked: `go test ./...`; `hostd --self-test` 12/12; unit tests on temp git repositories
  (blockers, losses, reflog, branch rules, restore); web app at 390 px (preview sheet,
  "Remove worktree", "(worktree removed)" in the Branch row).
  - Real check 2026-12-03 on `repo-a`: the agent wrote an ignored `plans/` report; Archive
  kept the worktree with an Inbox note listing `plans/ — 1 files`; "Remove worktree" after
  confirming removed the folder and the empty `agent/<id>` branch; the main checkout was
  untouched. Resume of that task afterwards recreated the worktree on a new `agent/<id>`
  branch at the task's start commit, copied the 4 included files again and resumed the
  Claude conversation; Mark done, Remove worktree and Archive then cleaned it up again.
- ~~**#X Auto-archive Done tasks after N days (added 2026-12-06, proposed by the user).**~~ **Done 2026-12-09:** `workspace.auto_archive_after_days` (default 7, 0 = off), checked hourly by the monitor; on the live database (2026-12-09) the first round would archive 4 tasks, none with a worktree. Mark
 done keeps the worktree on purpose: the Changes view reads it and Resume continues in it.
 Removal waits for Archive, which nobody remembers once a task is off the Active list.
 hostd would archive a finished (COMPLETED, FAILED or CANCELLED), not-yet-archived task once it
 has had no activity for N days.
 It would use the archive rules from item C with an empty body, so nothing is ever deleted
 without a confirmation.
  - Measured 2026-12-06 in the live database: 7 Done tasks still hold a worktree (70 MB under
  `~/.personal-ai-workspace/worktrees`, the oldest from 2026-12-05). All 4 archived tasks that
  had a worktree had it removed, so cleanup works; only the trigger is manual.
  - Rules to keep:
    - Archive only when the removal preview has no blockers and no losses. Otherwise leave the
    task as it is. Archiving would keep the worktree and add one Inbox warning per task, which
    is noise for a background job.
    - Never touch a task that is running, waiting for the user, or has a pending approval.
    - Resume already clears `archived` and recreates a removed worktree, so an auto-archived
    task can still be continued.
    - Record each auto-archive in the audit log as `system`.
  - Shape: a config value such as `tasks.auto_archive_after_days` (0 = off), checked by the
  existing monitor loop at most once an hour. Effort is small: one query plus a call to
  `Manager.Archive`.
  - Decided by the user 2026-12-06:
    - N defaults to 7 days.
    - FAILED and CANCELLED tasks are included.
    - The phone shows nothing special: an auto-archived task looks like any archived task.
    The audit log still records `system` as the actor.

### Stage 4 — choose where a task starts and review it from the phone

- ~~**#Y Show observed test and build results next to the task diff (planned in
  [plans/261207-1609-observed-check-results](../plans/261207-1609-observed-check-results/plan.md)).**~~
  **Done 2026-12-07.** Checks sit above Changes in the task sheet: the newest run of each test, build
  or lint command, ✓ / ✗ with the exit code / "result unknown" for piped or compound commands, the time,
  "code changed since", and the output tail with Open Terminal on a failure. Results come from Claude's
  `PostToolUse`/`PostToolUseFailure` hooks and Codex's rollout file, and are recorded, not verified.
  Checked on the phone on 2026-12-07 with real Claude and Codex tasks on a small Go repository. Codex
  results are best effort: no "code changed since", and a run is missing when Codex writes no rollout
  item for it. When an agent
  finishes, the phone already shows what changed. Showing what ran and how it ended lets
  the developer decide whether to continue or inspect the failure without searching terminal
  history. This is most useful for developers who review tasks from the phone.
  - Show the latest observed test and build results in **Changes**, with the command,
    pass or fail, and time. Open available failure details or jump to that task's Terminal.
  - Record a result when V-Agents can observe both the command and its exit status and
    associate them with the task and worktree. Agent-reported results remain in the #Q
    hand-off. Show "No check result recorded" when an observed result is unavailable.
  - Flag results when code has changed since the check. Verify the phone view with a
    passing check, a failed check, a subsequent edit, and a task with no recorded result.

- ~~**#Q Structured hand-off when the agent finishes (added 2026-12-05; planned in
 [plans/261205-1959-structured-handoff](../plans/261205-1959-structured-handoff/plan.md)).**~~
 **Done 2026-12-05.**
 Item I shows the agent's last message in the Inbox, but agents end with a file list, "all
 tests pass" without saying what ran, or the task restated, so the user still opens the diff
 or the terminal to decide. `BuildPrompt` (`internal/workspace/workspace.go`) gets a closing
 instruction so the last message is a hand-off a senior engineer would write, judged from
 the phone in under a minute. Format agreed with the user on 2026-12-05:
  - `State:` done | partial | not done | blocked | need decision, `Confidence:` HIGH | MED |
  LOW, and the one thing needed from the user, all on the first line (it is what a
  280-character alert excerpt shows).
  - `Changed` (behaviour, not a file list: the diff has that), `Checks` (each check with its
  command and passed / failed / skipped / blocked; "none run" when nothing ran), `Unclear`,
  `Decisions` (choices the user may disagree with, deviations from the request), `Risk`
  (what could break, one or two places in the diff to read first), `Next` (action and its
  owner).
  - Confidence follows the evidence: HIGH only when the checks that prove the main behaviour
  passed in this session; skipped or blocked key checks force LOW.
  - Plain text, about 15 lines, empty parts left out (except `Checks`), one or two lines after
  a small follow-up turn, in the task's language. Category focus for code review, debugging,
  research and operations.
  - Long material (diagrams, full analyses) goes into a file the hand-off names, so the Inbox
  stays short without losing it; for tasks told not to modify files (research, code review),
  the agent offers to write the file instead. Seen on 2026-12-05: a 3,658-character reply with
  a table and an ASCII payment-flow diagram buried a decision and a likely production bug.
  - Taken from a hand-off template the user found (Result / Evidence / Verification /
  Confidence / Handoff): skipped vs blocked, confidence tied to evidence, next-step owner,
  a separate Unclear part, observations kept apart from proposals. Not taken: file lists and
  raw output (the diff and the terminal have them) and fixed sections on every turn.
  - The app does **not** parse the hand-off: agents may ignore the instruction. Measure how
  often they follow it for 1–2 weeks; only then consider reading `State:` for an Inbox badge,
  as a separate item.
  - Real check 2026-12-05 (phase 1 deployed to launchd, three interactive tasks): **partly**.
  Claude coding (repo-a): full hand-off with `Checks` commands, one check skipped with a
  reason, `Next` with an owner, about 12 lines in Vietnamese, but a summary paragraph comes
  before `State:`. Codex coding (repo-d): starts with `State: done | Confidence: HIGH`,
  `Checks` shows blocked then passed on retry, no `Unclear`, `Risk` or `Next`. Claude research
  (repo-c): a 7,492-character analysis with diagrams, then the hand-off (`Confidence: MED`,
  `Checks` none run, `Next` offers to write a file). The Inbox keeps the first 4,000
  characters, so the hand-off never reached the phone. Quick follow-ups got one or two lines
  from both providers. Open: the instruction says "end your reply with" a hand-off while the
  format wants `State:` on the first line, and the research agent kept the long material in
  the reply instead of leaving it out. Fixed the same day (plan D6): the hand-off now opens
  the final reply, and tasks told not to modify files offer a file instead of pasting long
  material.
  - Re-check 2026-12-05 (Claude research, repo-c): **passed**. The reply opens with `State: done
  (…). Confidence: MED`, `Checks` says nothing was run (static reading), `Unclear` raises a
  likely bug (a status-3 order cannot be paid again), `Next` names the owner and offers a file
  in `plans/reports/`; all of it shows in the Inbox. Still open, moved to the follow-up: the
  agent pasted a 4,640-character "shortened" analysis after the hand-off, and Codex was not
  re-checked with the new wording (its first hand-off had no `Next`).
  - Follow-up from 2026-12-06 for 1–2 weeks (query in
  [phase-02](../plans/261205-1959-structured-handoff/phase-02-real-check.md)): share of
  waiting-for-input notifications with `State:`, per provider; Codex `Next`; long material
  pasted into replies; how often the diff or terminal was still opened just to see the state.
  - **Follow-up result, closed 2026-12-21.** Waiting-for-input replies since 2026-12-06 in
  hostd's database: Claude 39 of 40 carry the hand-off (34 with `State:`, 33 of them on the
  first line; 5 use the Vietnamese labels `Trạng thái:` / `Độ tin cậy:`, which the "task's
  language" rule allows; the one without is a progress note in the middle of a task). Codex 10
  of 10 with `State:` on the first line. Codex `Next`: 4 of 10; the 6 without are all small
  check tasks from 2026-12-06/07, and both Codex replies since (2026-12-20) have it. Long
  material: 4 replies over 2,500 characters, 3 with `State:` in the first 200 characters, 1 cut
  at 4,000. Diff or terminal opened just to see the state: not measurable (opening the
  Terminal tab is not logged; diff views are logged only since 2026-12-19 and were reviews
  before Mark done, see #J). By the phase-02 rule (high adherence): keep the instruction as it
  is. No Inbox badge from `State:`: it would have to read both label languages, and no need
  was seen; add one only if the user asks.
- ~~**#R Choose the starting point of a task (added 2026-12-05).**~~ **Done 2026-12-05;
 checked on the iPhone with repo-b 2026-12-06** (main checkout on a feature branch: the default
 task started from fetched `origin/master` without its 3 commits; "Branch from" the feature branch
 started at its head; VPN off gave the `base_fetch` warning and the task ran). A new worktree starts from `origin/master`
 (`workspace.default_base_ref`), fetched first; if the fetch fails it uses the local ref and the
 Inbox says so (`base_fetch`). "Branch from" (`branch_from`) takes a branch, an `origin/…` ref or a
 commit. Default isolation is `worktree`, with a per-repository override (`workspace.repositories`).

### Stage 5 — stalled tasks and plan limits

- **#A Detect stalled tasks: the part that is done.** The rest of #A is open in the roadmap.
  - **Done 2026-12-20: the quiet task alert, without matching screens.** An interactive
  RUNNING task with no hook for `agents.stall_alert_minutes` (default 5, 0 = off; counted from
  hostd's start at the earliest, so a restart gives the whole time again) and the same visible
  screen at two captures one poll apart gets one Inbox item "No activity for N min" (Open
  terminal) and the alert a waiting-for-input task gets (`agent.stalled`). The task's state does
  not change. Not repeated while the task stays quiet; a new hook, or a changed screen that then
  stays for N minutes, arms it again. Only a hash of the screen is kept in memory; no screen
  text is stored or sent. Not for tasks waiting for input or approval, nor headless tasks.
  Checked: unit tests with a fake clock and a fake session (one alert, changing screen, re-arm
  by hook and by screen, skipped tasks, restart) and `scripts/gate.sh full`. No self-test step:
  no mock scenario stays RUNNING with no hook and an unchanged screen, and the setting is in
  whole minutes. Not checked with a real Claude or Codex session stopped by a limit or a login.
- **#L Plan limits and reset times (added 2026-12-03). Done for Codex and Claude (2026-12-20):**
 the rollout's `rate_limits` (5-hour `primary`, weekly `secondary`) are kept per window, newest
 wins, and served by `GET /usage/agents`. The Resources tab shows one card per installed agent
 (limits with reset time and countdown, a stale window hatched, today / 7 days / all tokens,
 output by model, top tasks). Claude's 5-hour and weekly readings come from Claude Code's status
 line in hostd's tasks (`hostd statusline`, which then prints the owner's own line); Claude's
 per-model weekly window is not in the status line.
 **Before any task (2026-12-21):** hostd also reads, every minute, the usage Claude Code caches
 in `~/.claude.json` and the newest Codex rollout, so the cards show limits with no hostd task
 run. Chosen over calling the usage APIs with the sign-in tokens (always fresh, but it reads the
 Keychain and could rotate Claude Code's token). Limit: Claude Code refreshes its cache only when
 it reads the usage (measured: still 09:41 at 13:00 on 2026-12-21 with a session open), so a
 Claude reading can be hours old; the card says how old. Revisit the token route if, after a
 week, Claude's "As of" is usually over an hour old when the app is opened.
 **Straight from the agents (2026-12-21, user: "nothing limited by the app"):** that gap closed
 without touching tokens. Every 5 minutes hostd runs `claude -p /usage` (a local command: no
 model turn, no transcript; Claude Code fetches with its own sign-in and rewrites the cache) and
 asks `codex app-server` for `account/rateLimits/read`; Claude sessions outside hostd can also
 report through `hostd statusline --limits-file`. The token tiles now sum every Claude
 transcript and Codex rollout on the Mac by day, and the card dropped its breakdown (model
 split, top tasks, task count) at the user's request. Not shown: Codex usage from other
 surfaces (`account/usage/read` has it as daily account totals); add if asked.
 On a Claude Max or ChatGPT plan the
 limit, not the cost, is what stops work. Show % used and time to reset (5-hour and weekly
 windows) for Claude and Codex in the Resources tab, and the reset time in item A's
 rate-limit alert. `internal/usage` only sums tokens and cost today. Orca says it "reads
 local agent state", so the data likely exists on the Mac, but the source is not named:
 time-box a spike to find it for each agent. If there is no reliable source, keep only the
 reset time parsed from the rate-limit screen in item A.
  - Evidence of need (2026-12-06): **no limit hit recorded** on this Mac: 0 in hostd's events
  and notifications (22 tasks since 2026-11-29), 0 of the 9 API error messages in Claude
  transcripts (`~/.claude/projects`, about 30 days kept), 0 in Codex sessions
  (`~/.codex/sessions`). So L is planned together with N, after A, not before J. Revisit
  sooner if a limit stops a task.
  - Sources found in Pygg Sync (2026-12-06), to confirm against the installed CLIs in the spike:
    - Claude: the status line command receives `rate_limits.five_hour` and
    `rate_limits.seven_day` (Pro/Max) in its documented JSON input. hostd already writes a
    per-task `claude-settings.json` passed with `--settings` (`internal/agent/claude/claude.go`),
    so a `statusLine` entry pointing at a hostd subcommand can forward the numbers like the
    hooks do. It runs only in interactive sessions, and it replaces the user's own status line
    inside hostd tasks unless the hostd command also runs the original one (Pygg Sync wraps it).
    - Claude, alternative: `GET https://api.anthropic.com/api/oauth/usage` with the Claude Code
    sign-in token, read only, never refreshed (refreshing would rotate it under Claude Code).
    Pygg Sync reads the token from `~/.claude/.credentials.json`; on macOS Claude Code keeps it
    in the Keychain, so check where it is before choosing this route. Undocumented endpoint.
    - Codex: start `codex app-server` and call the JSON-RPC method `account/rateLimits/read`
    after `initialize` (no login, prompt or thread). Returns used percent, window and reset
    time per limit.
    - Keep the last reading with its age (Pygg Sync shows a reading for up to 6 hours), because
    Codex is only read again after it is used.
- ~~**#N Choose model and effort per task (added 2026-12-05).**~~ **Done 2026-12-20.** A task
 may name a model and a reasoning effort when it is created (API `model`, `effort`; a folded
 "Model and effort" section in the new-task form); both are stored on the task, shown in the
 sheet's Technical details and passed at every launch and resume: Claude `--model`,
 `--effort`; Codex `-m` after the subcommand and `-c model_reasoning_effort="…"` beside the
 approval policy (Codex has no dedicated effort flag; `-c` is already used for hooks). Empty
 keeps the agent's default and leaves the command line as it was. `GET /providers` lists per
 provider whether it takes a model and which efforts: Claude from `claude --help` (2.1.334),
 Codex from the model catalog of codex-cli 0.177.3 (`codex debug models`, union of every
 model's `supported_reasoning_levels`), because its help lists none. API:
 [api.md](api.md#tasks). Simple tasks (tests, renames, docs) can now use a lighter model or
 lower effort; pairs with L.
  - Checked: `scripts/gate.sh full`; golden argv for both providers with and without the
  fields (the existing golden argv tests unchanged), a value with a quote and a semicolon
  stays one argument; validation and `400` naming the provider and allowed efforts; stored
  values used at launch and resume (fake provider); migration on an existing database;
  browser spec creating a mock task with a model and finding it in the sheet. Both installed
  CLIs parse the flags in every position hostd uses (an unknown trailing flag is reported,
  not `-m`, `--model` or `--effort`), checked without starting a session.
  - Not checked: a real Claude or Codex session launched or resumed with a model and an
  effort; what each CLI shows for an unknown model; whether Codex refuses or ignores a level
  the chosen model does not support (the catalog lists them per model, hostd per provider).
  Claude Code 2.1.334 prints a warning and uses its default effort for an unknown `--effort`
  value, which hostd never sends.

### Stage 6 — operations and token safety (closed 2026-12-21, user)

Goal (written down on closing): while the user is away from the Mac, hostd keeps running and the
phone keeps control, and only the user's own devices can control it. Met: tasks survive sleep and
a hostd crash (#G), the phone says plainly when hostd is down (with the app open), only 2 tokens
are active (`iphone`, `mac-browser`; `hostd token list` 2026-12-21), and dangerous commands show
whole before Approve (S1). What is left had no measured pain and is parked below with triggers.
"Token" here meant both the sign-in token (#F, S-items) and model tokens (#4).

- **#G Host asleep or hostd down.**
  - Sleep: **done 2026-12-02.** `power.keep_awake` (default on, macOS) holds
  `caffeinate -i -s -w <hostd pid>` while any task is RUNNING or waiting for the user and
  releases it when none are (checked every 10 s); state shown in `/host/status` and the
  Resources tab. Verified on the Mac with a real Codex task (assertion held, then released
  after cancel). Not covered: closing the lid without an external display still sleeps;
  an interactive task left WAITING_FOR_INPUT keeps the Mac awake until it is cancelled.
  - Supervision: **done 2026-12-02.** `deploy/launchd-agent.sh install` runs hostd as a
  launchd user agent (RunAtLoad, KeepAlive) from `~/.personal-ai-workspace/bin`. Verified:
  after `kill -9` launchd restarted it within the 10 s throttle and the tailnet URL answered
  200; Claude and Codex were found on the agent's PATH.
  - Host not responding: **done 2026-12-20 for an app already open.** A 502, 503 or 504 with
  no JSON `{error}` (the proxy answering for a stopped hostd) becomes "hostd is not responding",
  with the launchd restart time and where the log is, instead of "HTTP 502"; hostd's own 503
  keeps its text. When the event stream drops, the app asks `/health`, and the top bar reads
  "hostd not responding" instead of "reconnecting"; the Terminal tab says the same. Checked:
  browser spec `host-down`. Not covered: opening the app while hostd is down still shows the
  proxy's own error page, since the service worker caches nothing by design (the app always
  loads from hostd); serving a cached page then would change that decision.
- **#4 Token usage for interactive Codex: done (2026-12-20).** `codex.Provider.Usage` reads the
 last `token_count` event of the rollout the hooks name (path guard under `$CODEX_HOME/sessions`),
 with the model from `turn_context`; input counts uncached tokens only, as for Claude. Usage is
 stored per model for both agents and served per agent by `GET /usage/agents`.
- **Security hardening S1/S3/S5 (2026-12-06): done, deployed and checked on the iPhone.** From
 `plans/reports/security-assessment-261206-1108-hostd-security-report.md`; plan
 `plans/261206-1138-security-hardening-approval-host-smudge/`. S1: the phone shows the whole
 command (spacing kept, hidden characters as markers), a request stored cut cannot be approved
 (409), the Inbox quick Approve only for a one-line command of at most 120 characters, risk high
 for unreadable commands. S5: `Host` allow-list (421, DNS rebinding); a valid token is never
 locked out; bounded auth audit rows. S3: smudge filters are blanked too (user chose to drop the
 2026-12-03 exception). Covered by unit tests and the `approval_review`, `host_check` and
 `lockout` self-test steps. Phone check 2026-12-06 through the ts.net URL: the app connects (no
 421, no lockout) and a high-risk `rm -rf …` approval showed whole and was rejected from the
 phone. Not seen on the device: Review in place of quick Approve for a long command (self-test
 only). S2 is the user's repo-b settings; S6–S9 are parked below.
- **govulncheck: fixed 2026-12-21.** The first run (v1.1.4) found 28 reachable vulnerabilities.
 24 were in the Go 1.25.10 standard library (`net/http`, `crypto/tls`, `crypto/x509`, `os`,
 `net/textproto`, `net/url`, `encoding/asn1`), most fixed only in Go 1.26.9–1.26.12; the one
 closest to hostd's own boundary was GO-2026-4970 (`os.Root` escape via a symlink plus a trailing
 slash, used when local files are copied into worktrees). The other 4 were in modules:
 `golang.org/x/image` (snapshot fonts), `golang.org/x/text`, and `golang.org/x/net/http2` and
 `quic-go/http3` pulled in by gin. Fixed by moving `go.mod` to Go 1.26.12 and upgrading
 `golang.org/x/net` 0.65.0, `golang.org/x/text` 0.45.0, `golang.org/x/image` 0.49.0 and
 `quic-go` 0.59.1 (`x/crypto` 0.61.0 and `x/sys` 0.51.0 came with `x/net`); govulncheck then
 reports none. Run it with the toolchain's own GOROOT: the `go` on PATH (1.22) switches
 toolchain and then fails with "compile: version … does not match go tool version".

### Other done items

- ~~**#1 Alert when Codex waits for hook trust.**~~ **Done 2026-12-02.** Interactive tasks
 stopped at a startup screen no hook can report (Codex "Hooks need review" / "Trust this
 folder?", Claude workspace trust) move to WAITING_FOR_APPROVAL with an Inbox item (Open
 terminal) and a webhook alert, and return to RUNNING when the screen clears or a hook
 arrives. Covered by unit tests and the `startup_prompt` self-test step (mock agent);
 still to confirm with real Codex/Claude on the phone (item 3). Item A generalises it.
- ~~**#5 Prompt starting with**~~ `-` ~~**broke a Codex launch.**~~ **Done 2026-12-02.** Codex now
 gets `--` before the prompt, so a pasted bullet list (`- fix X`) is the prompt, not an
 option. Checked against codex-cli 0.172.0 for `codex`, `codex resume`, `codex exec` and
 `codex exec resume`: without `--` it exits with "unexpected argument"; with it the full
 hostd argv parses.
- ~~**#B View a task's changes (worktree diff).**~~ **Done 2026-12-02.** The task sheet's
 "Changes" section lists what the task changed since its first launch (`base_commit`;
 older tasks fall back to their branch start or HEAD, with a note): commits, uncommitted and
 new untracked files. Tap a file for its coloured, redacted diff. Read-only git (see
 [security.md](security.md)). Covered by the workspace and task unit tests and the `diff`
 self-test step.
- **Terminal tab after a session closes: done 2026-12-02.** The Terminal tab used to show
raw drawing codes once tmux was gone. Cancel and resume now save the final rendered screen
before closing the session; a session that vanished on its own shows its raw log with
control sequences stripped.

- **Phone UX simplification: done 2026-12-06.** After the Pygg Sync comparison the phone now
answers "does anything need me" without opening anything:
  - The Work tab has a summary band ("1 needs approval · 2 need reply"); tapping it opens the
  Inbox.
  - Each card shows the agent's last reply in two lines. `GET /tasks` returns `last_replies`,
  cut to 280 characters.
  - The task sheet leads with pending approvals, then the last reply with the reply box. IDs,
  SSH, output and the timeline sit under a closed "Technical details".
  - Inbox lines read "Needs reply · repo · 2m ago" and started items are hidden.
  - A new task needs only instructions; the first line becomes the title.
  - Filled buttons reach 4.86:1 contrast.
  - A swipe from the left edge closes the sheet or returns to the previous tab, following the
  finger.
  - Checked: `go test ./...`, `hostd --self-test` 16/16, sandbox CDP checks, and the iPhone with
  real Claude and Codex tasks, including an approval card for `rm -rf`
  ([report](../plans/261206-1400-phone-ux-simplification/reports/cook-261206-1403-phone-ux-sandbox-verification-report.md)).
  - Known trade-off: the open sheet redraws once per agent turn, which closes an expanded file
  diff.
  - Follow-up 2026-12-06 (seen on the iPhone): answered approvals still read "Needs approval"
  with an amber or red bar in the Approvals tab, and old questions kept "Needs reply". The
  notifications API now attaches each item's current state (`open`, `outcome`, `inbox_fit`,
  `task`; one batch query each for approvals, tasks and the newest items), so the Inbox loads
  with one request instead of joining approvals and tasks itself. Answered items read Approved /
  Rejected / Expired / Answered / Replied / Task done / Task cancelled / Task failed, get a grey
  bar and leave the Approvals and Problems filters
  ([plan](../plans/261206-2210-inbox-item-state/plan.md)). Pagination left out: 30-day
  retention, about 16 items a day, about 47 KB per load; revisit above about 200 KB.

- **Browser tests and a quality gate: done 2026-12-09.** No automated test ran the web app
  before; the self-test's `hud` step only drew a dashboard image in Go, and now says so. Added:
  - `hostd --sandbox-serve`: the self-test sandbox (mock agent by default), kept running for tests.
  - Five Playwright specs (WebKit, iPhone preset): connect, approve, question, reply, new task.
  Each was checked against the bug it guards (`a2d2016`, `cfa5915`, `8d1d487`).
  - `scripts/gate.sh fast|full` and a GitHub Actions workflow running `full` on pull requests and pushes to `main`.
  - iOS-only paths stay on the iPhone checklist ([testing](testing.md#browser-playwright),
  [plan](../plans/261209-1329-browser-e2e-gate/plan.md)).

## Sequencing history

Previous sequencing (2026-12-06):

Web Push (T, done 2026-12-05) → Q (done 2026-12-05) → U (done 2026-12-05) → R (done 2026-12-05)
→ V (done, deployed 2026-12-09) → J → A → rest of G → 4 → F → N + L → spike for 2. Do W, S, O, P, M and 9 only
when the need shows up (W has a measurable trigger; O, M and 9 need GitLab or Jira in the app).
X is small, depends on nothing and its questions are answered, so it can fill any free slot (done 2026-12-09).

Changes on 2026-12-06 (Pygg Sync review, re-ranked on measured data, agreed with the user):
how each item was judged — is the pain real (count in hostd's database 2026-11-29 to
2026-12-06 and in agent transcripts), what one occurrence costs (task stuck vs one extra
tap), security change, technical certainty, effort (estimated, not measured).

- V first: 2 of 2 agent questions expired unanswered (task stuck), and the question already
reaches hostd, so the spike is small.
- W parked: 3 approvals in 8 days, none repeated, 0 taps saved; trigger written under W.
- N + L moved after F: no limit hit recorded; L's data sources are known, so it is ready
when needed.
- J keeps its place on judgment only: viewing diffs is not logged, so there is no count.

Changes on 2026-12-05 (second Orca review): structured hand-off (Q) first because it is a few
lines and makes every phone alert more useful; choosing the starting point (R) next because
branching from the IDE checkout's `HEAD` can put unrelated commits into an MR; model/effort
(N) paired with plan limits (L); S, O and P added as conditional.

Changes on 2026-12-03 (after the Orca review): the phone reply loop (I, D, E) moved to the
front because it is used every day; worktree setup (K) joined cleanup (C) because missing
local files break builds in worktrees today; diff notes (J) added; plan limits (L) paired with
stalled-task detection (A), which moved down from first place.

Changes on 2026-12-02: items 3 and 5 moved to the front; item 1 widened into a general
stalled-task detector (A); diff view (B), worktree cleanup (C) and host sleep (G) added because
the old backlog did not cover them; items 10 and 11 closed for lack of data.

## Reference: Orca review (2026-12-03)

[Orca](https://orca.dev) (Stably AI, MIT, macOS/Windows/Linux desktop plus iOS/Android
companion) solves the same problem with far more scope. Read from its docs and changelog
(version 1.4.287); Orca was not installed or run.

**Taken into the backlog:** last-message preview and short replies from the phone (I, D),
`.worktreeinclude`-style file copy (K), workspace cleanup (C), diff notes sent to the agent
(J), plan limits and reset times (L), start from Jira/GitLab (M).

**Not taken, and why:**

- Coordinator/worker orchestration, bots, Slack/Linear triggers: built for teams of agents; a
single supervisor with up to 4 parallel tasks does not need them.
- Orca Relay, cloud VMs, remote servers: Tailscale + launchd + caffeinate already cover access
and uptime; Relay needs an Orca sign-in and processes connection metadata, a poor fit for a
company-managed Mac.
- Embedded browser, design mode, computer use, mobile emulator, plugins, dictation, 27+
agents: no observed pain point; each extra agent is an adapter to maintain.
- Scheduled automations: useful later, not needed now.

**Where this app differs:** alerts to Teams (Orca sends only push notifications through
APNs/FCM; its webhooks are inbound only, and Teams is not mentioned); no Orca account or
relay, a browser is enough on the phone; diff notes from the phone once J is done.

**Open:** how Orca's phone app behaves over FortiClient VPN, and whether prompts or terminal
output pass through Orca Relay (its telemetry page only says payloads are encrypted and
metadata is processed).

### Follow-up (2026-12-05)

Second pass over Orca's six feature groups (Agents & sessions, Diff review & Git, Browser &
Design Mode, CLI/MCP & automations, Orchestration, Bots & Mobile), using a summary the user
kept in [orca-summary.md](orca-summary.md). Checked against Orca's docs on 2026-12-05:

- Orca launches every supported agent with its full-autonomy flag by default (Claude
`--dangerously-skip-permissions`, Codex `--dangerously-bypass-approvals-and-sandbox`), on the
view that "the worktree itself is the sandbox"; launch arguments can be changed in Settings →
Agents. This app keeps the user's own permission settings (`claude_permission_mode: default`,
`codex_approval_policy: ""`) and sends approvals to the phone. **Keep this difference**: a
worktree separates files, not credentials, network or the rest of the disk.
- Orchestration is experimental, and its panel and switch are "temporarily unavailable".
- The mobile companion is in beta.
- Each repo has a base ref (usually `origin/main`); each worktree picks a start-from ref
(base ref, another branch, a commit, or a remote branch).

**Taken:** structured hand-off (Q), starting point per task (R), same task with the other agent
(S), model/effort per task (N), MR comments and failed pipelines back to the agent (O),
scheduled prompts (P), and a 5-minute starting value for stalled-task detection (A).

**Not taken, added to the list above:** Design Mode (frontend only), line/hunk staging and
conflict resolution (desktop work the IDE already does), MCP scoped per workspace (each repo
already has its own agent config). Some Orca bot integrations run through Orca Cloud, one more
reason to skip bots.

**Note for parallel tasks:** item K copies the same `.env` into every worktree, so parallel
tasks share databases, Redis, Kafka consumer groups and ports. Nothing in the app isolates
them; separate these per task when running integration tests in parallel.

## Reference: Pygg Sync review (2026-12-06)

[Pygg Sync](https://github.com/nambean/Pygg-Sync) (MIT, Rust PC agent and hooks, Tauri desktop
app, Flutter phone app, self-hosted Node relay with end-to-end encryption) follows and controls
coding agents on a PC from a phone. Read from its README, `docs/architecture.md`,
`docs/agents.md`, ADRs 0002–0004 and the modules `quota`, `claude_usage`, `statusline`, `rules`,
`queue`, `conversation` and `projects` on 2026-12-06; not installed or run. The repository was
created on 2026-11-27, has one main author, unsigned binaries, and is Windows-first (macOS and
iOS are build-it-yourself).

**Different approach.** Pygg Sync observes agents wherever they run (16 agents, terminal or
IDE) through global hooks and controls only runs it starts itself, headless with `claude -p`
(ADR 0004); it never types into an interactive session. This app owns the session instead:
tasks in tmux and worktrees, an 8-state lifecycle, a real terminal, diffs and the hand-off.
For one Mac with Claude and Codex, reached over Tailscale with Teams as fallback, owning the
session stays the better fit.

**Taken:** questions as buttons (V); "always allow" with strict matching, scoped to one task
(W, parked: 0 repeated approvals measured); the usage-limit data sources for L; the rate-limit reset time for A;
evidence that global observe-only hooks plus `--resume` work for 2.

**Not taken, and why:**

- Relay and end-to-end encryption: Tailscale already encrypts end to end (WireGuard) without
a server outside the tailnet. ADR 0004 also records that remote-control prompts and replies
crossed the relay unencrypted when it was written; the current code seals replies, not
checked further.
- Away mode (approvals reach the phone only after 60 s without keyboard or mouse input): tasks
started by hostd always send approvals to the phone, so there is nothing to switch.
- Remote desktop (Windows, NVIDIA GPU), home-screen widget (a Home Screen web app on iOS cannot
show one), in-app SSH and SFTP (a browser cannot open raw SSH), several PCs and phones, 16
agents: no observed pain point, and each extra agent is an adapter to maintain.
- Fail-open hooks (ADR 0002): already the case here; `hostd hook` returns 0 on every error
(`cmd/hostd/main.go`). Pygg Sync caps hook I/O at 350 ms; hostd waits up to 5 s for
non-approval events, which only matters if hostd hangs while still accepting connections.

**Follow-up (2026-12-07).** The project check summary inspired #Y, which shows observed
test and build results per task next to its diff.

**Smaller idea, not added:** a chat view of the last 30 transcript messages (the Inbox already
shows the last reply and the Terminal tab the rest).


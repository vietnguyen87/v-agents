# Project roadmap

Last updated: 2026-12-02. Status of what exists and a prioritised backlog to pick up later.
Acceptance status against the spec lives in [product-requirements.md](product-requirements.md);
this file is the working backlog.

## What exists today

| Area | State |
|---|---|
| `hostd` daemon: YAML config, SQLite (WAL) + migrations, backup/restore | working, tested |
| Token auth (hashed, rotate, revoke, lockout), audit log, secret redaction, no public exposure | working, tested |
| Tasks: 8-state lifecycle, queue, cancel, resume, archive; tmux sessions survive client and daemon restarts; worktree isolation | working, tested |
| Claude Code adapter: hooks → status, phone approvals, tokens + cost | verified with real Claude Code |
| Codex CLI adapter: hooks via `-c` → status, phone approvals (interactive only), resume, tokens (headless only) | verified with codex-cli 0.172.0; one-time hook trust ([install](install.md#codex-cli-optional)) |
| Web app (phone-first), five tabs: Work, Terminal, Resources, Chat (EN/VI commands), Inbox (Approve / Reject / Open terminal) | working, tested |
| Alerts to a chat webhook while the app is closed ("Waiting for your input", "Needs your approval") | verified with a real Teams flow |
| Connection profiles: LAN, FortiClient VPN, Tailscale, SSH tunnel | Tailscale (`tailscale serve`) verified from an iPhone on Wi-Fi and 4G; SSH tunnel is the fallback; LAN and FortiClient not tested from a phone |

## Backlog

Items are grouped by the order to do them in (reviewed 2026-12-02). Numbers 1–11 are the
original backlog ids, letters A–G were added in that review and H during the phone checks; all stay stable when items
move. Items 1, 3, 5, B and H are done; items 10 and 11 are closed.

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

### Done items from Stage 1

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

### Stage 2 — stalled-task detection and alert links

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
- **#E Direct link in webhook alerts.** `notification.Compose` sends no URL today. Add a link to
   the Inbox item (ids only, no content) so one tap from Teams opens the approval.

### Stage 3 — daily use from the phone

- **#D Quick reply from the Inbox.** For "Waiting for your input", type or pick a reply
   ("continue", "run tests", free text) in place instead of opening the Terminal tab. Uses the
   existing `SendInput`.

### Stage 4 — operations

- **#C Clean up worktrees.** The code only runs `git worktree add`; nothing calls
   `worktree remove` or `prune`, and archiving a task leaves its worktree and branch. On
   archive, remove the worktree when it is clean; when it has uncommitted changes keep it
   and warn.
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
   - Still open: the app should tell "host not responding" (Tailscale up, hostd down: 502)
     apart from "network error", instead of a blank page.

### Stage 5 — usage and token safety

- **#4 Token usage for interactive Codex.** Hooks report `transcript_path`
   (`~/.codex/sessions/…/rollout-*.jsonl`); `codex.Provider.Usage` ignores it today. Parse the
   rollout's token events and validate the path is under `~/.codex` (as Claude does for
   `~/.claude`). Mostly informational on a ChatGPT plan; matters when paying per token.
- **#F Protect the token without a native app.** Per-device tokens with expiry or sliding
   expiry, plus "sign out other devices". Covers most of the reason for item 8.

### Stage 6 — larger or conditional

- **#2 Adopt Claude/Codex sessions started outside hostd.** Sessions launched directly in a
   terminal are invisible to the app; the workaround is to always start them through hostd.
   Hooks are registered at launch, so a likely approach is to list the provider's recent
   sessions and "resume into hostd" by provider session id. Do a small time-boxed spike
   before writing a plan.
- **#8** Native Flutter app: OS keychain for the token (the web app keeps it in local storage) and a
   built-in SSH terminal. Low priority; item F is the cheaper answer to the token concern.
- **#9** GitLab commands (pending_merge_requests, check_mr, review_mr, approve_mr, merge_mr) and the
   `merge_request.updated` event source. Only if reviewing MRs from this app is actually
   wanted; otherwise drop (other tools already cover it).

### Done

- ~~**#1 Alert when Codex waits for hook trust.**~~ **Done 2026-12-02.** Interactive tasks
   stopped at a startup screen no hook can report (Codex "Hooks need review" / "Trust this
   folder?", Claude workspace trust) move to WAITING_FOR_APPROVAL with an Inbox item (Open
   terminal) and a webhook alert, and return to RUNNING when the screen clears or a hook
   arrives. Covered by unit tests and the `startup_prompt` self-test step (mock agent);
   still to confirm with real Codex/Claude on the phone (item 3). Item A generalises it.
- ~~**#5 Prompt starting with `-` broke a Codex launch.**~~ **Done 2026-12-02.** Codex now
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

### Closed (won't do)

- **#10** Bubble Tea desktop TUI: tmux and the web app already cover the desktop.
- **#11** Task progress percentage and interactive-session cost: no provider reports either
    (Claude reports cost only for headless runs; Codex reports none), so any number would be
    made up.

## Known issues outside this project
- The user's Codex `notify` setting points to an mcp_agent_mail `notify_wrapper.sh` that fails
  with "No such file or directory" (seen in Codex logs on 2026-12-01).

## Suggested order
Stage 1 (3, 5, 7 and H done) → A → E → D → C, G → 4 → F → spike for 2. Do 9 only if GitLab in
the app is wanted.

Changes from the previous order: items 3 and 5 moved to the front; item 1 widened into a
general stalled-task detector (A); diff view (B), worktree cleanup (C) and host sleep (G)
added because the old backlog did not cover them; items 10 and 11 closed for lack of data.

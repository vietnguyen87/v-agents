# Task lifecycle: one interactive Claude Code task, from creation to archive

References: commit `19feaf7cd035b2c2f3e1c56a3f33b5e861c41eb0` (`git rev-parse HEAD`). A reference is `path:line` or `path:first-last` at that commit.

This document describes what the code does today. It proposes no changes. The self-test results come from `./bin/hostd --self-test <report.json>`, run on this commit on 2026-12-19: 17 of 17 steps passed. Every other statement comes from reading the code. The self-test uses the built-in mock agent and never Claude Code (`internal/selftest/sandbox.go:289-303`, `internal/selftest/run.go:40`). The mock sends the same hook protocol as the Claude adapter (`internal/agent/mock/mock.go:1-3`).

## Terms used below

- **Event**: a row in `events` (`id, type, source, severity, task_id, session_id, session_seq, message, payload, created_at`; `migrations/0001_initial.sql:63-75`). It is written by `Bus.Publish` (`internal/event/bus.go:119-159`), which runs the Inbox projector in the same transaction (`internal/event/bus.go:145-149`, `internal/app/app.go:97`). The projector writes a `notifications` row only for the types in `notifiable` (`internal/notification/inbox.go:30-41`, `internal/notification/inbox.go:55-98`). The stored `payload.last_message`, or a warning's `payload.detail`, goes into `notifications.detail` (`internal/notification/inbox.go:63-66`).
- **Audit**: a row in `audit_logs` (`actor, action, target, detail, created_at`), written by `Auditor.Record` (`internal/security/audit.go:25`, `migrations/0001_initial.sql:158-165`).
- **Transition**: `shared.transitionLocked` (`internal/task/manager.go:161-206`). It writes `tasks.status, status_reason, updated_at, last_activity_at`, plus `finished_at` when the new status is final (`internal/storage/sqlite/task_repo.go:105-139`, `internal/domain/task.go:98-107`). In the same transaction it writes the audit row `task.transition`, the event `task.status_changed` and any notices passed with it (`internal/task/manager.go:174-195`). The allowed moves are listed in `internal/domain/task.go:35-44`.

## 1. POST /api/v1/tasks

- **Starts**: the route `internal/api/server.go:110` calls `Server.createTask` (`internal/api/handlers.go:189-201`), which calls `Lifecycle.Create` (`internal/task/lifecycle.go:52-167`).
- **Defaults and checks**:
  - The title must be 1-200 characters and the description at most 20000 (`internal/task/lifecycle.go:53-59`).
  - The provider defaults to the configured one (`internal/task/lifecycle.go:66-68`) and the mode to `interactive` (`internal/task/lifecycle.go:73-75`).
  - Isolation defaults to the repository's setting, else `workspace.default_isolation` (`internal/task/lifecycle.go:126-131`, `internal/task/lifecycle.go:171-179`), whose built-in default is `worktree` (`internal/config/config.go:198`).
  - `branch_from` needs worktree isolation and must resolve now (`internal/task/lifecycle.go:135-148`).
- **Rows**: one `tasks` insert (`internal/task/lifecycle.go:149-158`, `internal/storage/sqlite/task_repo.go:22-25`) with these columns: `id, title, description, repository_id, repo_path, working_dir, branch` (the current branch), `provider, category, mode, isolation, base_ref, status=CREATED, created_at, updated_at, last_activity_at`. Audit `task.create` (`internal/task/lifecycle.go:159-160`).
- **Events**: `task.created` (`internal/task/lifecycle.go:161-162`). It is not in `notifiable`, so no notification is written.
- **Then**: with `"start": true`, `Create` calls `Start` (`internal/task/lifecycle.go:163-165`). `Start` writes audit `task.start` (`internal/task/lifecycle.go:250`). If all slots are busy it moves the task to `QUEUED` (`internal/task/lifecycle.go:251-254`); otherwise it calls `launchLocked` (`internal/task/lifecycle.go:255`). The default number of slots is 4 (`internal/config/config.go:202`). Queued tasks start from `Monitor.schedule` (`internal/task/monitor.go:190-207`).

## 2. Worktree and start point

- **Starts**: `launchLocked` (`internal/task/lifecycle.go:260`).
  - A known worktree whose folder is gone is first recreated by `restoreWorktreeLocked` (`internal/task/lifecycle.go:279`, `internal/task/worktree.go:419-437`).
  - A new worktree is made only when the task has none, has a repository, and `needsWorktree` says so (`internal/task/lifecycle.go:284`). `needsWorktree` (`internal/task/lifecycle.go:404-416`) always makes one for `worktree` and never for `none`. For `auto` it makes one when another active task already works in the main checkout (`internal/storage/sqlite/task_repo.go:78-84`).
- **Start point**: `startPoint` (`internal/task/worktree.go:56-99`) uses `base_ref`, else `workspace.default_base_ref`, whose built-in default is `origin/master` (`internal/config/config.go:198`).
  - A remote-tracking ref is fetched first, with audit `worktree.fetch` (`internal/task/worktree.go:66-70`).
  - A missing ref the user chose fails the launch (`internal/task/worktree.go:82-87`).
  - A missing default ref falls back to HEAD with a `base_ref_missing` warning (`internal/task/worktree.go:88-90`).
  - A failed fetch uses the local copy with a `base_fetch` warning (`internal/task/worktree.go:91-96`).
- **Worktree**: `Workspace.CreateWorktree` (`internal/workspace/workspace.go:81-101`) runs `git worktree add -b agent/<first 8 id chars>` at `<worktree root>/<repo>-<first 8 id chars>`.
- **Rows**: `tasks.worktree_path, branch, working_dir`, saved before the task is `RUNNING` (`internal/task/lifecycle.go:295-301`, `internal/storage/sqlite/task_repo.go:141-143`). `tasks.base_commit` is the HEAD of the working directory, or the empty tree, at the first launch (`internal/task/lifecycle.go:312-319`). It is stored with the `RUNNING` transition (`internal/storage/sqlite/task_repo.go:117-119`).
- **Events**: `worktree.warning` for a start-point warning (`internal/task/lifecycle.go:303-305`). `prepareWorktree` copies the `.worktreeinclude` files; when it has problems it writes audit `worktree.include` and the event `worktree.warning` with kind `include_copy` (`internal/task/worktree.go:33-49`). Both warnings make a notification.

## 3. Launch in tmux

- **Starts**: `launchLocked` (`internal/task/lifecycle.go:320-392`).
  - A new hook token is made (`internal/task/lifecycle.go:320`).
  - The prompt comes from `promptFor` (`internal/task/lifecycle.go:395-400`), which calls `workspace.BuildPrompt`. That function joins the category guidance, the title, the description, a worktree line and the hand-off instruction (`internal/workspace/workspace.go:176-198`).
- **Claude command line**: `claude.Provider.Launch` (`internal/agent/claude/claude.go:80-131`).
  - It writes a settings file that registers 8 hooks. The PermissionRequest hook waits the approval timeout plus 15 s (`internal/agent/claude/claude.go:84-101`).
  - A new task gets `--session-id <new uuid>`; a resumed one gets `--resume <id>` (`internal/agent/claude/claude.go:103-113`).
  - `--settings`, an optional `--permission-mode` and `-- <prompt>` follow (`internal/agent/claude/claude.go:114-120`).
- **Files**:
  - `claude-settings.json` in the task folder (`internal/task/lifecycle.go:331-335`).
  - A launch spec `launch-<8>.json` holding the command line, the working directory and the hook token (`internal/task/lifecycle.go:341-351`). `hostd run-agent` deletes it when it reads it (`internal/session/launcher.go:18-24`).
- **tmux**: `Runner.Start` runs `hostd run-agent --spec …` with `tmux new-session -d` and `remain-on-exit on` (`internal/task/lifecycle.go:356`, `internal/session/tmux.go:77-98`). `pipe-pane` copies the pane output to `<task dir>/<8>.log` (`internal/task/lifecycle.go:361`).
- **Rows**:
  - An `agent_sessions` insert (`internal/task/lifecycle.go:337-340`, `internal/task/lifecycle.go:353`) with `id, task_id, provider, tmux_session, working_dir, state=active, log_path, created_at, updated_at`. Its `provider_session_id` is the uuid from the Claude launch.
  - The `RUNNING` transition (`internal/task/lifecycle.go:364-384`, `internal/storage/sqlite/task_repo.go:110-123`) also writes `tasks.session_id, hook_token_hash, provider_session_id`, sets `exit_code` and `finished_at` to NULL, sets `archived` to 0, and writes `started_at` on the first launch. `tasks.provider_session_id` stays empty until a hook proves that the conversation exists (`internal/task/lifecycle.go:365-369`).
- **Events**: `task.status_changed` and `agent.started` (`internal/task/lifecycle.go:381-384`). The notification for `agent.started` is stored as already read (`internal/notification/inbox.go:93-97`). A failed launch moves the task to `FAILED` and publishes `agent.failed` (`internal/task/lifecycle.go:261-269`).

## 4. Hook events

- **Path**:
  - Claude runs `hostd hook --provider claude --event <E>` (`internal/task/lifecycle.go:324-326`). The `hook` command (`cmd/hostd/main.go:350-377`) posts stdin to `/api/v1/hooks/<provider>/<E>?task_id=…` with `X-Hook-Token` (`internal/agent/hookclient/hookclient.go:54-80`). It waits 5 s, or 2 h for PermissionRequest (`cmd/hostd/main.go:360-363`). On any error it exits 0 and prints nothing (`cmd/hostd/main.go:364-370`).
  - The route accepts loopback callers only (`internal/api/server.go:91`). It calls `Server.hook` (`internal/api/handlers.go:720-736`), which calls `HookHandler.HandleHook` (`internal/task/hooks.go:29-97`).
- **Every hook**:
  - The token hash and the provider must match the task (`internal/task/hooks.go:37-39`).
  - The session is marked hooked, any startup-prompt wait is cleared, and `transcript_path` is kept in memory (`internal/task/hooks.go:47-51`).
  - `tasks.last_activity_at` is updated (`internal/task/hooks.go:52`, `internal/storage/sqlite/task_repo.go:157-159`).
  - The first `session_id` reported is written to `tasks.provider_session_id` (`internal/task/hooks.go:58-62`).
- **Per event**:
  - `UserPromptSubmit`: back to `RUNNING` from a waiting status (`internal/task/hooks.go:80-81`).
  - `PostToolUse`: closes an approval the user answered in the terminal, then moves to `RUNNING` and records checks (`internal/task/hooks.go:66-69`, `internal/task/hooks.go:157-172`).
  - `PostToolUseFailure`: on an interrupt in an interactive Claude task with no pending approval, moves to `WAITING_FOR_INPUT`; otherwise to `RUNNING`. Then it records checks (`internal/task/hooks.go:70-79`).
  - `Notification`: a permission prompt moves the task to `WAITING_FOR_APPROVAL` and publishes `agent.permission_requested` without an `approval_id`, so the notification offers no approve or reject. Any other notification moves the task to `WAITING_FOR_INPUT` and publishes `agent.waiting_for_input` (`internal/task/hooks.go:135-153`, `internal/notification/inbox.go:67-77`).
  - `Stop`: see section 7. `SessionEnd`: collects token usage (`internal/task/hooks.go:84-90`).
  - `PermissionRequest`: see section 5.
- **Before the first hook**: `Monitor.watchStartupPrompt` (`internal/task/monitor.go:69-111`) reads the screen during the first 2 minutes. On Claude's folder-trust screen (`internal/agent/claude/claude.go:53-58`) it moves the task to `WAITING_FOR_APPROVAL` with `agent.permission_requested`, and back to `RUNNING` when the screen goes away.

## 5. An approval request and its decision

- **Starts**: `HookHandler.onPermission` (`internal/task/hooks.go:175-254`) calls `approval.Manager.Create` (`internal/approval/approval.go:113-141`).
- **Request rows**: an `approval_requests` insert with `id, task_id, session_id, provider, action, target, reason, risk_level, tool_input` (at most 8000 bytes), `input_cut, status=pending, created_at, expires_at`. `expires_at` is now plus the timeout, 300 s by default (`internal/config/config.go:209`). The decision channel exists in memory only (`internal/approval/approval.go:136-139`).
- **Request events**: a transition to `WAITING_FOR_APPROVAL` and `agent.permission_requested`, whose payload carries `approval_id, action, target, risk_level, expires_at`. Its severity is `critical` when the risk is high (`internal/task/hooks.go:185-193`, `internal/task/manager.go:285-293`). The notification carries `approval_id` and offers approve and reject (`internal/notification/inbox.go:35`, `internal/notification/inbox.go:62`).
- **Decision**: `POST /api/v1/approvals/:id/approve|reject` (`internal/api/server.go:136-137`) calls `Server.decide` (`internal/api/handlers.go:613-631`), which calls `Manager.Decide` (`internal/approval/approval.go:198-215`), which calls `deliver` (`internal/approval/approval.go:270-292`).
  - A conditional UPDATE writes `status, decision_note, decided_at` while the request is still pending (`internal/storage/sqlite/approval_repo.go:37-41`). Only then is the decision sent on the channel.
  - The API writes audit `approval.approve` or `approval.reject` (`internal/api/handlers.go:629`).
  - Questions (`AskUserQuestion`) take `POST …/answer` instead (`internal/approval/approval.go:220-238`).
- **Back in the hook** (`internal/task/hooks.go:201-231`): a transition to `RUNNING` ("approval allow delivered to provider"), audit `approval.allow` or `approval.deny`, and the event `approval.decided`. The hook prints Claude's `hookSpecificOutput` (`cmd/hostd/main.go:371-375`, `internal/agent/hookclient/hookclient.go:86-107`).
- **No answer in time**: the status becomes `expired`, with audit `approval.expired` and `agent.permission_requested` carrying `expired_approval_id` (`internal/task/hooks.go:235-251`). The hook then gives no answer, so Claude shows its own prompt.
- **Answered in the terminal**: the status becomes `answered` and `approval.decided` is published (`internal/task/hooks.go:157-172`, `internal/task/hooks.go:264-270`).

## 6. Check recording

- **Starts**: `observeCommands` (`internal/task/checks.go:29-52`) runs on `PostToolUse` and `PostToolUseFailure`. For Claude, `BashRunFromHook` (`internal/agent/bashrun.go:20-61`) builds the run from the hook payload: the `Bash` command, `tool_use_id` and `duration_ms`.
  - `PostToolUse` means exit 0.
  - On `PostToolUseFailure`, the exit code is parsed from the `error` text.
  - A background or interrupted `PostToolUse` is dropped.
- **Filter**: `recordCommandRuns` (`internal/task/checks.go:77-135`).
  - `check.Classify` keeps only test, build and lint commands (`internal/check/classify.go:45`, `internal/task/checks.go:93-96`).
  - A reported working directory outside the task's work tree is dropped (`internal/task/checks.go:97-99`).
  - The result is set by `internal/task/checks.go:104-113`.
  - For a fail or an interrupt, the output tail is redacted and cut to 2000 characters (`internal/task/checks.go:114-116`).
  - hostd records HEAD and a fingerprint of the work tree only for a run that matches its hook and is at most 30 s old (`internal/task/checks.go:117-119`).
- **Rows**: a `check_runs` insert that does nothing on a duplicate `(task_id, ref)` (`internal/storage/sqlite/check_run_repo.go:19-23`, `migrations/0008_check_runs.sql:3-21`). Its columns are `id, task_id, session_id, provider, ref, kind, check_text, result, exit_code, output_tail, duration_ms, recorded_head, fingerprint, observed_at, created_at`. Each task keeps its 50 newest rows (`internal/task/checks.go:128-130`).
- **Events**: `check.recorded` (`internal/task/checks.go:131-133`), with no notification.
- **Reading**: `GET /api/v1/tasks/:id/checks` calls `Lifecycle.Checks` (`internal/task/checks.go:236-286`). It works out at read time whether the work tree changed since each run (`stale`).

## 7. Waiting for input and a reply

- **Stop**: `onStop` (`internal/task/hooks.go:99-113`).
  - `collectUsage` (`internal/task/manager.go:239-259`) upserts `agent_usage` on `(task_id, session_id)` (`internal/usage/tracker.go:21-33`, `internal/storage/sqlite/usage_repo.go:18-21`) and publishes `usage.updated`.
  - An interactive task then moves to `WAITING_FOR_INPUT` with `agent.waiting_for_input`. The payload's `last_message` is Claude's `last_assistant_message`, redacted and cut to 4000 characters (`internal/task/hooks.go:115-133`). It becomes `notifications.detail`.
- **Reply**: `POST /api/v1/tasks/:id/reply` (`internal/api/server.go:121`) calls `Server.replyTask` (`internal/api/handlers.go:448-469`), which calls `Lifecycle.Reply` (`internal/task/lifecycle.go:632-673`).
  - Only an interactive task in `WAITING_FOR_INPUT` takes a reply; otherwise the answer is 409 (`internal/task/lifecycle.go:639-642`, `internal/api/handlers.go:460-462`).
  - Control characters become spaces and the reply must be 1-2000 characters (`internal/task/lifecycle.go:645-655`).
  - The task moves to `RUNNING` ("reply sent") before the text is typed (`internal/task/lifecycle.go:657`).
  - `SendInput` types the text, pauses 150 ms and presses Enter, with audit `terminal.input` (`internal/task/lifecycle.go:584-615`).
  - Then come audit `task.reply chars=<n>` and `notifications.read_at` on the task's waiting-for-input entries (`internal/task/lifecycle.go:667-671`).
  - If the text cannot be typed, the task goes back to `WAITING_FOR_INPUT` (`internal/task/lifecycle.go:663-665`).
- **The reply text itself is written to no table.** Only its length is audited.

## 8. Completion

There are two ways to finish an interactive task.

- **Mark done**: `POST /api/v1/tasks/:id/complete` (`internal/api/server.go:116`) calls `Lifecycle.Complete` (`internal/task/lifecycle.go:430-437`), which calls `end` (`internal/task/lifecycle.go:443-475`).
  - It is allowed only from `WAITING_FOR_INPUT`.
  - The transition to `COMPLETED` sets `finished_at`. It publishes `task.status_changed` only, no `agent.completed` (`internal/task/lifecycle.go:455`).
  - Audit `task.complete`.
  - Pending approvals become `cancelled` (`internal/approval/approval.go:382-399`).
  - Ctrl-C is sent. After 3 s, `closeSession` saves the screen to `<8>.screen.txt` and kills the tmux session, and `agent_sessions.state` becomes `ended` with `ended_at` (`internal/task/manager.go:223-230`, `internal/storage/sqlite/agent_session_repo.go:47-53`).
- **The agent process exits**: `Monitor.Poll` runs every 2 s (`internal/task/manager.go:100-102`, `internal/task/monitor.go:44-59`). `checkSession` (`internal/task/monitor.go:115-142`) sees a dead pane and calls `finishLocked` (`internal/task/monitor.go:162-186`).
  - `agent_sessions.state` becomes `exited`, usage is collected and pending approvals are cancelled.
  - Exit 0 gives `COMPLETED` with `agent.completed`. Any other code gives `FAILED` with `agent.failed`. Either way `tasks.exit_code` is written.
  - A missing pane gives `FAILED`, `session.disconnected`, `agent.failed` and `agent_sessions.state=lost` (`internal/task/monitor.go:144-159`).

## 9. Archive and worktree removal

- **Starts**: `POST /api/v1/tasks/:id/archive` (`internal/api/server.go:118`) calls `Server.archiveTask` (`internal/api/handlers.go:278-289`), which calls `Lifecycle.Archive` (`internal/task/worktree.go:198-252`). Only a finished task can be archived.
- **No live worktree, or the user keeps it**: `tasks.archived=1` (`internal/storage/sqlite/task_repo.go:149-155`) and audit `task.archive` (`internal/task/worktree.go:209-223`). No event is published.
- **Otherwise**: `settleWorktree` (`internal/task/worktree.go:313-337`).
  - It first closes the tmux session if it is still there (`internal/task/worktree.go:345-360`).
  - Then `Workspace.RemoveWorktree` (`internal/workspace/cleanup.go:525-558`) takes a new preview. Blockers refuse the removal, and the loss hash must match (`NoLossHash` when the user confirmed nothing).
  - It runs `git worktree remove` without force, and `update-ref -d` on the branch when the branch holds nothing.
- **Rows after a removal attempt**: `tasks.archived=1` and, when the worktree was removed, `worktree_removed_at` (`internal/task/worktree.go:238-245`). Audit `task.archive` with counts (`internal/task/worktree.go:246`).
- **Events after a removal attempt**: only when the worktree was kept, `worktree.warning` with kind `worktree_kept`, which makes a notification (`internal/task/worktree.go:247-249`, `internal/task/worktree.go:375-392`).
- **Automatic archive**: every hour, a finished task with no activity for `auto_archive_after_days` (7 by default) is archived as actor `system`, but only when nothing would be lost (`internal/task/monitor.go:255-330`, `internal/config/config.go:198`).

## Which self-test step exercises each stage

| Stage | Self-test step (`internal/selftest/run.go:60-93`) |
|---|---|
| 1 Create | every step: `CreateTaskFor` posts `start:true` (`internal/selftest/sandbox.go:297-303`) |
| 2 Worktree, start point | `start_point`, `worktree_lifecycle`, `concurrency_recovery` (auto isolation) |
| 3 Launch in tmux | `move` (headless mock; checks that the tmux session is alive) |
| 4 Hook events | `startup_prompt`, `reply`, `move`; the mock sends Claude-shaped hooks |
| 5 Approval | `move` + `act` (headless), `approval_review`, `question` |
| 6 Checks | `diff` (its `stepChecks` part, `internal/selftest/run.go:492-545`) |
| 7 Waiting, reply | `reply` |
| 8 Completion | `restart_and_done` (Mark done); `act`, `reply` (exit 0); `concurrency_recovery` (lost) |
| 9 Archive, removal | `worktree_lifecycle`; no step covers automatic archive |

No step runs Claude Code. The `realagent` tests (`docs/testing.md`) were not run.

## Questions

### a. Is the original request kept unchanged across a reply, a resume and a hostd restart?

- **Stored request**: yes. `tasks.title` and `tasks.description` are written once, by the insert (`internal/task/lifecycle.go:150-156`). None of the task store's updates writes them (`internal/storage/sqlite/task_repo.go:105-167`).
- **Prompt sent to the agent**: no table stores it. It is built from the row at launch (`internal/task/lifecycle.go:395-400`) and passed on the command line through the spec file, which `run-agent` deletes (`internal/session/launcher.go:24`).
- **Reply**: it changes only the status (`internal/task/lifecycle.go:657`). The reply text joins the agent's conversation; hostd keeps only its length (`internal/task/lifecycle.go:667`).
- **Resume** (`internal/task/lifecycle.go:480-516`):
  - With a known conversation, Claude gets `--resume <id>` and an empty prompt (`internal/task/lifecycle.go:396-397`, `internal/agent/claude/claude.go:108-109`). The request then lives only in Claude's own transcript.
  - Without one, the task restarts in a new session with the prompt rebuilt from the unchanged row, but without the earlier replies (`internal/task/lifecycle.go:378-380`).
- **hostd restart**: the row is unchanged and the agent keeps running (see c).

### b. What does hostd observe itself, and what does it take from the agent's report?

- **Observed by hostd**:
  - Whether the tmux pane exists or has died, and the exit status that becomes `tasks.exit_code` and `COMPLETED` or `FAILED` (`internal/task/monitor.go:127-141`, `internal/task/monitor.go:162-186`). The exit status is the agent's own process exit, passed on by `run-agent` (`internal/session/launcher.go:63-75`).
  - `base_commit` (`internal/task/lifecycle.go:312-319`) and the worktree it created.
  - HEAD and the work-tree fingerprint when a check is recorded, and the stale flag when checks are read (`internal/task/checks.go:117-119`, `internal/task/checks.go:260-284`).
  - Screen text for startup prompts (`internal/task/monitor.go:93-97`).
- **Taken from the agent's report**:
  - Every status driven by hooks: waiting for input, needs approval, working.
  - `session_id`, `transcript_path` and `last_assistant_message`.
  - The command text, `tool_use_id`, exit code (0 on `PostToolUse`, parsed from the error text on failure), output, duration and working directory of each check (`internal/agent/bashrun.go:20-61`). hostd only classifies the text and runs no check itself (`internal/task/checks.go:92-119`).
  - Token usage, read from Claude's transcript file (`internal/agent/claude/claude.go:135-148`).
- **The schema says the same**: check rows are "recorded results, not verified ones" (`migrations/0008_check_runs.sql:1-2`).

### c. What survives a hostd restart, and what is lost?

- **Survives**:
  - Every SQLite row.
  - The tmux sessions and the agents in them: they run on their own tmux socket (`internal/session/tmux.go:64-69`).
  - The agents' environment, including the hook token whose hash is in `tasks.hook_token_hash` (`internal/task/lifecycle.go:341`, `internal/task/hooks.go:37`).
  - The task folder (logs, settings, saved screens) and the worktrees.
  - `Recover` (`internal/task/monitor.go:221-242`, called at `internal/app/app.go:232`) keeps a live session, finishes a dead one and marks a missing one `FAILED` ("unrecoverable after daemon restart"). Queued tasks wait for the next poll.
- **Lost**:
  - Pending approvals: they become `expired` (`internal/task/monitor.go:223`). Their in-memory channels are gone (`internal/approval/approval.go:93-94`).
  - The in-memory maps (`internal/task/manager.go:83-86`, `internal/task/hooks.go:22-23`, `internal/task/lifecycle.go:29`): transcript paths until the next hook reports one again, "hooked" and startup-prompt marks, Codex transcript read offsets (the next read starts from the file's tail), and the worktree-busy flags.
  - Hooks sent while hostd is down: the hook client drops them silently (`cmd/hostd/main.go:364-370`).

### d. What differs for Codex, and for headless mode?

- **Codex**:
  - It gets 6 hook events, with no `Notification` and no `PostToolUseFailure` (`internal/agent/codex/codex.go:75`). They are set with `-c hooks.…` (`internal/agent/codex/codex.go:81-84`).
  - No session id is known at launch; it comes from the first hook (`internal/agent/codex/codex.go:108-109`, `internal/task/hooks.go:58`).
  - The hook-trust and folder-trust screens are detected on screen (`internal/agent/codex/codex.go:52-71`).
  - Checks come from the rollout file. No run matches its hook, so there is no fingerprint and the stale flag is unknown (`internal/agent/codex/rollout.go:25-33`, `internal/task/checks.go:117`).
  - The interrupt and lost-hook moves to `WAITING_FOR_INPUT` are for Claude only (`internal/task/hooks.go:72`, `internal/task/hooks.go:268`).
  - Usage is read in headless mode only (`internal/agent/codex/codex.go:166-169`).
- **Headless mode**:
  - Claude runs with `-p --output-format stream-json` and Codex with `exec --json` (`internal/agent/claude/claude.go:105-106`, `internal/agent/codex/codex.go:89-94`). Standard output is also copied to `<8>.jsonl` (`internal/session/launcher.go:44-49`).
  - `Stop` does not set `WAITING_FOR_INPUT` (`internal/task/hooks.go:103-105`); the task ends when the process exits (section 8).
  - Reply is refused (`internal/task/lifecycle.go:639`) and there is no startup-prompt watch (`internal/task/monitor.go:71`).
  - Usage and cost come from the result line (`internal/agent/claude/claude.go:136-139`). A Codex session id is read from the log at exit (`internal/task/monitor.go:166-174`).
  - `codex exec` never asks for approval (`internal/agent/codex/codex.go:42`).

## Not verified by running

The self-test passed in this session, but it drives the mock agent, not Claude Code. Every statement below therefore comes from reading the code only:

1. Everything that is specific to Claude Code:
   - its command line and settings file (section 3);
   - the folder-trust screen;
   - the real hook payloads (`tool_use_id`, `last_assistant_message`, `transcript_path`, the error text that holds the exit code);
   - the stdout format of the PermissionRequest answer;
   - usage read from its transcript.
2. The row and column lists of every stage. The self-test checks API responses, not table contents.
3. Audit rows of every stage, the `task.created` and `usage.updated` events, and the `terminal.input` and `task.reply` audit details.
4. Stage 8 Mark done: Ctrl-C, the closing of the session 3 s later, the saved `.screen.txt`, and the absence of `agent.completed`.
5. Stage 9 automatic archive, `update-ref -d` beyond the clean case that `worktree_lifecycle` covers, and the fact that a plain archive publishes no event.
6. Question a: that no code path writes `title` or `description` after the insert, and that resume sends Claude an empty prompt. `restart_and_done` only shows indirectly that a restarted task gets its prompt again, because the mock picks its scenario from that prompt.
7. Question b: that hostd runs no check command itself.
8. Question c: approvals expiring at restart, the loss of in-memory state, and hooks dropped while hostd is down. `concurrency_recovery` checks only that live sessions are re-attached and that a lost one fails.
9. Question d: everything about Codex, and headless mode for Claude. `move` and `act` run the mock in headless mode.

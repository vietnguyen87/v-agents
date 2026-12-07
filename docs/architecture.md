# System architecture

## Shape

A modular monolith: one `hostd` process holds every domain module. The only other
processes are the agents themselves, each running in its own tmux session on a
dedicated tmux server (`tmux -L personal-ai-workspace`).

```text
 phone / desktop browser ──HTTPS/WSS (or SSH tunnel)──┐
                                                       ▼
┌──────────────────────────── hostd (single process) ───────────────────────────┐
│ api (Gin)  REST /api/v1 · WS /api/v1/events/stream · static web client          │
│   │                                                                            │
│ task ── session(tmux) ── agent registry ─┬─ claude adapter                     │
│   │          │                           ├─ codex adapter                      │
│   │          │                           └─ mock adapter (tests)               │
│ approval   workspace (repos, worktrees, context, path guard)                   │
│ event bus ─ notification inbox     command registry (chat)                     │
│ resource monitor    usage tracker    security (tokens, audit, redaction)       │
│ storage: SQLite via GORM (WAL), embedded SQL migrations                         │
└───────────────┬────────────────────────────────────────────────────────────────┘
                │ tmux new-session … hostd run-agent --spec <file>
                ▼
      tmux pane ── claude / codex (real PTY) ── hooks: hostd hook → POST 127.0.0.1 /api/v1/hooks/…
```

## Modules (`internal/`)

| Package | Role (spec §8) |
|---|---|
| `task` | Task Manager: lifecycle state machine, launch, queue, cancel, mark done, resume, archive and worktree removal (`worktree.go`), monitor loop, restart recovery, hook handling |
| `session` | Session Manager: tmux wrapper (dedicated socket), in-pane launcher (`run-agent`) |
| `agent` + `agent/claude`, `agent/codex`, `agent/mock` | Agent Adapter Registry and adapters; capabilities are explicit |
| `workspace` | Context Manager: repositories, git worktrees (`workspace.go`), `.worktreeinclude` copy (`include.go`), worktree removal preview and restore (`cleanup.go`), prompt assembly, category guidance, the hand-off instruction appended to every first prompt (format only, never parsed); read-only task diffs (`diff.go`); the shared hardened git runner (`gitrun.go`) |
| `command` | Tool Registry: typed parameter schemas, read/write permission, handlers, EN/VI intent parser |
| `approval` | Permission Manager: requests, validation, delivery to waiting provider hooks |
| `event` | Event Manager: persisted in-process bus with global cursor and per-session order |
| `notification` | Inbox derived from important events; the alert loop (`alerts.go`): Web Push to subscribed phones (`webpush*.go`, `subscriptions.go`), Teams webhook as fallback (`webhook.go`) |
| `resource` | Resource Monitor: CPU/memory/disk/load, thresholds, history |
| `usage` | Usage Tracker: provider-reported tokens/cost only |
| `power` | Keeps the Mac awake (`caffeinate`) while tasks are active |
| `security` | Tokens, lockout, audit log, log redaction, filesystem boundaries |
| `storage`, `storage/sqlite` | Records, SQLite open/migrate/backup/restore |
| `api` | HTTP/WebSocket translation only; no business rules |
| `app` | Composition root and listeners |
| `selftest`, `snapshot` | Sandboxed end-to-end check and dashboard rendering |

## Agent execution

1. `task.Manager.launchLocked` picks the working directory (creating a worktree when the
   task's isolation is `worktree`, or `auto` and another active task uses the repository; see
   [Worktree lifecycle](#worktree-lifecycle)), asks the provider for its
   command line, writes a private launch
   spec (argv, env with a per-task hook token) and starts
   `tmux new-session -d … -- hostd run-agent --spec FILE`. Arguments are passed as argv,
   never through a shell. On the first launch it also records the commit the work starts at
   (the new worktree's HEAD, or the main checkout's HEAD when no worktree was made) as
   `base_commit`, the start of the task's diff.
2. `run-agent` deletes the spec, runs the agent attached to the pane's PTY and records the
   exit code (`remain-on-exit` keeps the last screen). The pane's raw bytes are also
   appended to `<session>.log` via `pipe-pane`. Before hostd kills a session (cancel,
   mark done, resume) it saves the rendered screen plus scrollback to `<session>.screen.txt`; once
   tmux is gone the Terminal tab shows that file, or the raw log with control sequences
   stripped if no screen was saved (full-screen agents then show text without layout).
   Interactive agents run without the alternate screen (Claude:
   `CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=1`; Codex: `--no-alt-screen`), because tmux keeps no
   scrollback there and the Terminal tab could only show the last screenful.
3. Claude Code is started with `--session-id` and `--settings` that register hooks
   (SessionStart, UserPromptSubmit, Notification, PermissionRequest, PostToolUse, Stop,
   SessionEnd). Each hook runs `hostd hook`, which posts the event to the daemon on
   loopback with the task's hook token. The task's `provider_session_id` is stored only
   when a hook (or the headless log) reports it, because Claude can exit at its trust
   screen before the conversation exists; Resume without one starts the task again in a
   new session.
   Codex CLI gets the same hooks per launch as `-c hooks.<Event>=[…]` overrides (SessionStart,
   UserPromptSubmit, PostToolUse, PermissionRequest, Stop, SessionEnd; no Notification event).
   `~/.codex/config.toml` is never edited.
4. The monitor loop (2 s) checks each active session: dead pane → COMPLETED/FAILED by exit
   code; missing session → FAILED (lost) + `session.disconnected`.

Client connections never change task state. Closing the app or losing the network leaves
agents running; reconnecting replays missed events from the client's cursor.

## Worktree lifecycle

**Launch** (a task that needs isolation, first launch):
1. **Start point** (`task.Manager.startPoint`): the task's `base_ref` (its "Branch from"), else
   `workspace.default_base_ref` (`origin/master`). A remote-tracking ref is fetched first
   (`workspace.FetchRef`) with the explicit refspec `+refs/heads/<b>:refs/remotes/<remote>/<b>` (so a
   narrow `remote.<name>.fetch` cannot leave it stale) and resolved by that full name (a local branch
   called `origin/master` cannot stand in for it); `<remote>/HEAD` is refused. No terminal prompt,
   `ssh -o BatchMode=yes -o ConnectTimeout=10` in place of any repository `core.sshCommand`, the stock
   upload-pack, only ssh/https/local transports (`GIT_ALLOW_PROTOCOL`), no credential helper or askpass, `--no-tags`, no
   submodules or auto maintenance, hooks disabled (`core.hooksPath` is `/dev/null`), at most 30 s
   (see [security](security.md)). Then:
   - fetch fails → the local ref is used, with a `worktree.warning` `base_fetch` (reason, commit used,
     when the ref last moved). No retry;
   - default ref missing in the repository → HEAD of the main checkout, with `base_ref_missing`;
   - a "Branch from" that no longer resolves → the launch fails (task FAILED). Refused at creation if
     it did not resolve then.

   The fetch runs while the task manager's mutex is held (`launchLocked` under `Start` or `Resume`).
   This is bounded (30 s, then the same 2-minute cap `worktree add` already had) but it delays other
   task actions meanwhile: a known trade-off.
2. `workspace.CreateWorktree` runs `git worktree add -b agent/<id8> <worktree_root>/<repo>-<id8> <start>`,
   where `<start>` is the commit from step 1 (`HEAD` when there is none).
3. `worktree_path`, `branch` and `working_dir` are saved at once, before the agent starts, so a
   later launch failure cannot lose track of the branch.
4. `workspace.CopyIncluded` copies the main checkout's `.worktreeinclude` files (see
   [install](install.md#local-files-in-worktrees)). A problem becomes one `worktree.warning`;
   the launch goes on.

The commit from step 1 becomes the task's `base_commit`, so the diff, archive and removal checks
work the same whatever the start point. Resume reuses the worktree and its base.

**Archive and removal** (`task.Manager.Archive`, `RemoveWorktree`):
1. A still-open agent session of the task is closed and waited for (up to 5 s), so the agent
   stops writing into the worktree.
2. `workspace.PreviewRemoval` reads blockers, losses, the branch action and `loss_hash`. Nothing
   changes yet.
3. `workspace.RemoveWorktree` builds the preview again, refuses on blockers, and compares
   `loss_hash` with the one the user confirmed. Only then `git worktree remove <path>` runs
   (never `--force`; a missing folder is pruned with `git worktree prune`). Files are never moved.
4. The branch is deleted with `git update-ref -d refs/heads/<branch> <base_commit>` only when it
   holds nothing new (rules in [api.md](api.md#worktree-removal)).
5. `tasks.worktree_removed_at` is set. The outcome goes to the audit log as counts only.

**Resume after removal** (`restoreWorktreeLocked`): the folder is gone, so git's list is pruned,
the worktree is added back at the same path from the branch (or as a new branch at `base_commit`),
`worktree_removed_at` is cleared in its own update, `.worktreeinclude` is copied again, and the
agent starts in the same `working_dir`.

**Locking:** archive and removal run their git calls outside the task manager's lock. A per-task
busy mark makes concurrent start, resume, archive or removal of that task fail with 409 until the
first one ends. Launch is different: worktree creation, restore and the include copy run while
the task manager's lock is held. This was accepted on 2026-12-03 and is to be measured on a real
repository (see [roadmap](project-roadmap.md)).

**Git runner** (`workspace/gitrun.go`): every git call uses the same hardened runner as task
diffs: `core.fsmonitor=false`, `--no-optional-locks`, literal pathspecs, clean and process filter
drivers blanked, `GIT_NO_LAZY_FETCH=1`, 64 MB output cap. Reads time out after 20 s; mutating calls
(`worktree add/remove/prune`, `update-ref`) after 2 min and also run with `core.hooksPath` set to
`/dev/null`. Smudge filters are not blanked, so they run during `worktree add` and restore (see
[security](security.md)).

## Approvals

`PermissionRequest` hook → `approval.Manager.Create` (risk classified, expires after the
approval window) → task WAITING_FOR_APPROVAL → `agent.permission_requested` event and an
Inbox entry with Approve/Reject. A decision is accepted only if the request is pending,
not expired, matches the task, and a hook is still waiting; it is then returned to Claude
as `{"behavior":"allow"|"deny"}`. Claude shows its own prompt in the terminal **while** the
hook waits, and the first answer wins. With no answer in time, the hook returns nothing and
the terminal prompt stays; the Inbox entry then offers "Open terminal".

An agent question (Claude's `AskUserQuestion`) arrives the same way but is answered, not
approved: the phone shows a question card (Inbox and task sheet), `POST …/answer` checks one
answer per question, and the hook returns `allow` with `updatedInput {questions, answers}`
(questions from the live hook payload). A plain Approve of a question is refused, since
Claude ignores an `allow` without answers.

An answer given in the terminal first closes the request as `answered`: a `PostToolUse` with
the same tool and target releases the waiting hook with no output, and a hook that goes away
while waiting (Claude kills it after No or Esc) closes it through the request context; an
interactive task then waits for input.
Codex uses the same PermissionRequest path in interactive sessions only; `codex exec` never asks
for approval.

## Restart recovery

On start: pending approvals are expired (their hooks are gone), then every active task is
checked against tmux. Live pane → kept and counted as re-attached (verified); dead pane →
finished by exit code; missing session → FAILED "unrecoverable after daemon restart".
QUEUED tasks start when slots are free. Nothing is re-run automatically.

## Events

`event.Bus.Publish` writes the event (global `seq`, per-session `session_seq`) and derived
notification in one transaction, then fans out to subscribers. Slow subscribers are marked
lagged and catch up from the database. See [api.md](api.md#websocket) for the protocol.

## Alerts and Web Push

`notification.Alerts` is the one loop that turns attention events into outbound alerts. It
reads the bus as a subscriber (never inside the event transaction) and handles only the types
in `pushTypes`: approval and permission prompts, waiting for input, completed, failed, and a
failed copy of local files into a worktree.

```text
event.Bus ── Alerts (one event at a time, in order)
               │  Compose: task title + fixed text; excerpt only where enabled
               ▼
           WebPush.Deliver ── one goroutine per subscribed phone; one 15 s deadline per event
               │  a phone accepted it? yes → done
               ▼  no (push off, no subscription, or every send failed)
           Webhook.Send ── Teams webhook, only when notifications.webhook_url is set
```

- Push first, Teams only as the fallback. Either destination may be off.
- The cursor is fixed when the loop is built: events already stored at startup are not alerted
  again after a restart. A subscriber that falls behind is replaced, and the gap is replayed from
  the database by cursor.
- Per send: TTL and urgency by kind. Approval and permission prompts: 300 s, high. Waiting for
  input: 3,600 s, high. Completed, failed and warnings: 21,600 s, normal. `Topic` is the task id
  without dashes (32 hex), so queued alerts for one task collapse.
- Retries: 429, 5xx and network errors are retried after 2 s and 10 s, or after `Retry-After`
  when it fits in the deadline. 404, 410 and `VapidPkHashMismatch` delete the subscription; other
  answers are kept as its `last_error`.
- Payload: JSON of at most 3,800 bytes before encryption (RFC 8291, aes128gcm, one record). The
  excerpt is cut first, then the title. Signing is RFC 8292 (ES256); the JWT `exp` is 12 h and a
  token is reused for an hour per push service origin.

### Subscription storage
- Table `push_subscriptions` (`migrations/0005_push_subscriptions.sql`): one row per device,
  owned by a client token (`token_id`, deleted with the token), `endpoint` unique, the device's
  keys, `key_hash` of the VAPID key it was made with, and the last delivery result.
- The VAPID private key is stored as PEM in `application_settings` under `push.vapid_private_key`.
  It is created on first start with push enabled.
- `SubscriptionStore.Prune` deletes rows with another `key_hash`, or whose token is revoked or
  missing. It runs at startup and before every send. A token keeps at most 10 rows; registering an
  eleventh drops the oldest.

### Service worker and phone app
- `apps/mobile/web/sw.js` (served at `/sw.js`): every `push` event shows a notification, because
  iOS revokes permission after a push that shows nothing. The tag is the task id with `renotify`
  on, so a newer alert for a task replaces the old one and still sounds. The app badge is set from
  the payload. The worker has no fetch handler and caches nothing.
- A tap stores its link in the Cache Storage `pending-link`, focuses an open window and posts the
  link to it, or opens the app. The page reads the stored link on start and when it becomes
  visible. Only `/` and `#tab=inbox&task=<id>` links are accepted.
- The "web push" section of `apps/mobile/web/app.js` keeps one subscription per connection profile
  (`pushProfileId`, so one host per phone), and re-registers a subscription the host has lost.

## Data

SQLite at `~/.personal-ai-workspace/data/workspace.db` (0600, WAL, busy timeout 5 s,
foreign keys, one writer connection). Tables: tasks, agent_sessions, repositories, events,
notifications, approval_requests, command_history, host_metrics, agent_usage,
application_settings, audit_logs, client_tokens, push_subscriptions, schema_migrations. Migrations are embedded
SQL files in `migrations/`, applied in order once. `tasks.base_commit` was added by
migration `0002_task_base_commit.sql`; tasks recorded before it keep an empty value.
`tasks.worktree_removed_at` was added by `0004_task_worktree_removed.sql` (null while the worktree
is present). `push_subscriptions` was added by `0005_push_subscriptions.sql`.

## Extension points

`agent.Provider` (new agents), `command.Command` (new tools, e.g. GitLab), `event.Hook`
(Inbox entries), `resource.Counter`. Outbound alerts are added as destinations of the alert loop
(see [Alerts and Web Push](#alerts-and-web-push)); `notification.Webhook` is the Teams fallback,
called by that loop. Multi-host, cloud sync, PostgreSQL and a push relay of hostd's own are
intentionally not implemented: Web Push goes straight from hostd to the browser's push service.

## Known limitations

- Without Web Push, mobile browsers suspend background tabs: alerts arrive only while the app is
  open; missed events are fetched on return. With Web Push on, a subscribed phone gets alerts while
  the app is closed (on iPhone, only from the Home Screen app; see
  [install](install.md#phone-alerts-optional)). With `notifications.webhook_url` set, a chat app
  can alert the phone instead (see [connectivity.md](connectivity.md)).
- Token usage for interactive Claude sessions comes from the transcript path reported by
  hooks and is held in memory; if the daemon restarts mid-session, usage for that session
  is not collected. Cost is reported only by headless runs.
- Claude's workspace-trust prompt (first run in a new folder) appears before hooks load,
  so it must be answered in the Terminal tab.
- Startup screens that no hook can report (Claude's workspace trust; Codex's hook trust and
  folder trust) are recognised by text on the visible pane (`PromptDetector`), checked on each
  poll only for interactive tasks, only until the first hook arrives and only in the first
  2 minutes after launch (or while one is announced). The task moves to WAITING_FOR_APPROVAL
  with an `agent.permission_requested` event (payload `terminal_prompt`, no approval id, so the
  Inbox offers Open terminal), and back to RUNNING when the screen clears or a hook arrives.
  This is the only screen reading; task state otherwise comes from hooks.
- Interactive Codex sessions report no token usage or cost; headless `codex exec` reports
  tokens only.
- Task diffs: tasks without a worktree work in the repository itself, so their diff includes
  changes made outside the task. A single line longer than 256 KB is dropped when a patch is
  cut. Files inside a nested git repository are not listed.
- Worktrees share ports, databases and credentials with the main checkout. Copied local files are
  copies, not isolation.
- A `worktree add` killed by its 2-minute timeout can leave an `agent/<id>` branch the database
  does not know; a re-launch then fails because the branch exists, and it must be deleted by hand
  (deferred, see [roadmap](project-roadmap.md)).
- Codex hooks run only after the one-time "Hooks need review" trust (see
  [install.md](install.md#codex-cli-optional)); until then the startup-screen check above is
  what alerts you. Headless `codex exec` skips untrusted hooks silently.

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
| `task` | Task Manager: lifecycle state machine, launch, queue, cancel, mark done, resume, monitor loop, restart recovery, hook handling |
| `session` | Session Manager: tmux wrapper (dedicated socket), in-pane launcher (`run-agent`) |
| `agent` + `agent/claude`, `agent/codex`, `agent/mock` | Agent Adapter Registry and adapters; capabilities are explicit |
| `workspace` | Context Manager: repositories, git worktrees, prompt assembly, category guidance; read-only task diffs (`diff.go`) |
| `command` | Tool Registry: typed parameter schemas, read/write permission, handlers, EN/VI intent parser |
| `approval` | Permission Manager: requests, validation, delivery to waiting provider hooks |
| `event` | Event Manager: persisted in-process bus with global cursor and per-session order |
| `notification` | Inbox derived from important events; optional outbound webhook for alerts |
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
   repository is busy), asks the provider for its command line, writes a private launch
   spec (argv, env with a per-task hook token) and starts
   `tmux new-session -d … -- hostd run-agent --spec FILE`. Arguments are passed as argv,
   never through a shell. On the first launch it also records the working tree's HEAD as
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

## Approvals

`PermissionRequest` hook → `approval.Manager.Create` (risk classified, expires after the
approval window) → task WAITING_FOR_APPROVAL → `agent.permission_requested` event and an
Inbox entry with Approve/Reject. A decision is accepted only if the request is pending,
not expired, matches the task, and a hook is still waiting; it is then returned to Claude
as `{"behavior":"allow"|"deny"}`. With no answer in time, the hook returns nothing and
Claude shows its own prompt in the terminal; the Inbox entry then offers "Open terminal".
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

## Data

SQLite at `~/.personal-ai-workspace/data/workspace.db` (0600, WAL, busy timeout 5 s,
foreign keys, one writer connection). Tables: tasks, agent_sessions, repositories, events,
notifications, approval_requests, command_history, host_metrics, agent_usage,
application_settings, audit_logs, client_tokens, schema_migrations. Migrations are embedded
SQL files in `migrations/`, applied in order once. `tasks.base_commit` was added by
migration `0002_task_base_commit.sql`; tasks recorded before it keep an empty value.

## Extension points

`agent.Provider` (new agents), `command.Command` (new tools, e.g. GitLab), `event.Hook`
(Inbox entries), `resource.Counter`. `notification.Webhook` forwards attention events to an
optional outbound webhook: it reads the bus as a subscriber (never inside the event
transaction) and replays from its cursor when it falls behind. Multi-host, cloud sync,
PostgreSQL and a push service of hostd's own are intentionally not implemented.

## Known limitations

- Mobile browsers suspend background tabs: real-time alerts arrive only while the app is
  open; missed events are fetched on return. With `notifications.webhook_url` set, a chat
  app can alert the phone instead (see [connectivity.md](connectivity.md)).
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
- Codex hooks run only after the one-time "Hooks need review" trust (see
  [install.md](install.md#codex-cli-optional)); until then the startup-screen check above is
  what alerts you. Headless `codex exec` skips untrusted hooks silently.

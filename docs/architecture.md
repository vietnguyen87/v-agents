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
│ storage/sqlite: SQLite via GORM (WAL), embedded SQL migrations · gitexec (git)  │
└───────────────┬────────────────────────────────────────────────────────────────┘
                │ tmux new-session … hostd run-agent --spec <file>
                ▼
      tmux pane ── claude / codex (real PTY) ── hooks: hostd hook → POST 127.0.0.1 /api/v1/hooks/…
```

## Modules (`internal/`)

| Package | Role (spec §8) |
|---|---|
| `task` | Task Manager: lifecycle state machine, launch, queue, cancel, mark done, resume, archive and worktree removal (`worktree.go`), monitor loop (with the hourly auto-archive of idle finished tasks), restart recovery, hook handling, check result recording (`checks.go`), verify runs (`verify.go`, through the `CheckRunner` port). Reaches the workspace through one `Workspace` port composed of `Repos`, `GitFacts`, `StartPoints`, `Diffs` and `Worktrees` (`ports.go`) |
| `check` | Check classifier: recognises test, build and lint commands in a shell line, and whether their exit status is the check's (`classify.go`) |
| `session` | Session Manager: tmux wrapper (dedicated socket), in-pane launcher (`run-agent`) |
| `agent` + `agent/claude`, `agent/codex`, `agent/mock`, `agent/clibin` | Agent Adapter Registry and adapters; capabilities are explicit. `agent/clibin` runs a CLI's `--version` for the claude and codex adapters' `Detect` |
| `workspace` | Context Manager: repositories (registry through `RepositoryStore`), git worktrees (`workspace.go`), `.worktreeinclude` copy (`include.go`), worktree removal preview and restore (`cleanup.go`), prompt assembly (title, description, numbered acceptance criteria), category guidance, the hand-off instruction appended to every first prompt (format only, never parsed; one more line asks about each criterion when there are any); read-only task diffs (`diff.go`). It decides which git commands run; `GitRunner` (`ports.go`) runs them |
| `gitexec` | The hardened git runner: implements `workspace.GitRunner` with real git processes (see [Git runner](#worktree-lifecycle)) |
| `checkexec` | The verify command runner: implements `task.CheckRunner` with `/bin/sh -c` in a process group of its own, a timeout, an output cap and an allowlisted environment (see [Check results](#check-results)) |
| `command` | Tool Registry: typed parameter schemas, read/write permission, handlers, EN/VI intent parser, confirmation tokens. Reaches storage and other modules through `command/ports.go` (`HistoryRepository`, `Events`, `Auditor`, narrow `Tasks`, `Usage`, `Host`, `Repositories`) |
| `approval` | Permission Manager: risk classification (`risk.go`), requests, validation, expiry, in-memory waiters and delivery to waiting provider hooks. Storage through `approval.Repository` (`ports.go`; SQLite adapter `storage/sqlite/approval_repo.go`); time from `domain.Clock` |
| `event` | Event Manager: persisted in-process bus with global cursor and per-session order |
| `notification` | Rules only: Inbox entries derived from important events (`inbox.go`), whether an Inbox item is still open and how it ended (`item_state.go`; `api` only loads the approvals, tasks and latest seqs it needs), the Inbox view the phone draws as-is: filters, folding per task, card buttons and whether a card takes a reply (`view.go`, `GET /inbox`), subscription rules (`subscriptions.go`), the alert loop (`alerts.go`) and message composition (`compose.go`). Delivery is behind `notification.Sender`: Web Push to subscribed phones (`notification/webpush/`, which also holds the VAPID key), Teams webhook as fallback (`notification/webhook/`) |
| `resource` | Resource Monitor: thresholds, alert cooldown, history retention. Reads the host through `resource.Sampler`, storage through `MetricRepository` (`ports.go`) |
| `sysmetrics` | Host sampler: CPU, memory, disk and load via gopsutil; implements `resource.Sampler`. Also `HostInfo` (`ssh-keygen` fingerprints of the SSH host keys) for `api.HostInfo` |
| `usage` | Usage Tracker: provider-reported tokens/cost per session and model, the newest plan-limit readings, and the agent cards (`cards.go`, `GET /usage/agents`); storage through `usage.Repository` and `usage.LimitStore` (`ports.go`) |
| `power` | Keeps the Mac awake (`caffeinate`) while tasks are active |
| `security` | Tokens, lockout, audit log, log redaction, filesystem boundaries; storage through `TokenRepository` and `AuditRepository` (`ports.go`) |
| `storage/sqlite` | SQLite open/migrate/backup/restore, the private row structs (`rows.go`) and one repository per module port (`*_repo.go`, `event_store.go`), `TxRunner` (`tx.go`) |
| `api` | HTTP/WebSocket translation only; no business rules. Calls the modules through the narrow interfaces in `api/ports.go`; DTOs in `dto.go` are the JSON contract |
| `app` | Composition root and listeners |
| `selftest`, `snapshot` | Sandboxed end-to-end check and dashboard rendering |

### Layers and the dependency rule

Ports and adapters, still one package per feature. Arrows point inward:

```mermaid
flowchart TB
  subgraph inbound[Inbound adapters]
    api["api: Gin handlers + DTOs (JSON contract)"]
    cli["cmd/hostd: CLI, hook client"]
  end
  subgraph core["Core: rules only, tested with fakes"]
    uc["task · approval · event · notification · command<br/>resource · usage · security · workspace · check"]
    ports["ports.go in each package:<br/>Repository · TxRunner · Clock · SessionRunner · GitRunner · Sender …"]
    domain["domain: entities, status machine, errors (no tags)"]
    uc --> ports --> domain
  end
  subgraph outbound[Outbound adapters]
    sqlite["storage/sqlite"]
    session["session (tmux)"]
    gitexec["gitexec · checkexec"]
    agents["agent/claude · codex · mock · clibin"]
    senders["notification/webpush · webhook"]
    sys["power · sysmetrics"]
  end
  app["app: composition root"]
  api & cli --> uc
  sqlite & session & gitexec & agents & senders & sys -. implement .-> ports
  app --> api & uc & sqlite & session & gitexec & agents & senders & sys
```

- **Rule.** A core package imports the standard library, `internal/domain`, other core packages and
  pure libraries (`uuid`, `yaml` in `config`, `x/text` in `command`). It never imports `gorm`,
  `database/sql`, `gin`, `gorilla/websocket`, `os/exec`, `net/http`, `gopsutil` or an adapter package. It declares what it needs as an interface in its own `ports.go`, with
  only the methods it calls. `internal/app` is the only place that knows the concrete types.
- **Domain.** `internal/domain` holds the entities without `gorm` or `json` tags. The SQLite adapter maps
  them to private row structs (`storage/sqlite/rows.go`); the api maps them to DTOs. The schema, the rules
  and the phone's JSON change independently.
- **Transactions.** A use case that writes more than one table runs inside `domain.TxRunner.WithinTx`. The
  SQLite `TxRunner` puts the transaction in the `ctx`, and every repository takes its connection from the
  `ctx`, so they all join it. Slow work (tmux, git) never runs inside a transaction.
- **Enforcement.** `internal/archtest` runs with `go test ./...`. It lists every package under `internal/`
  with `go list` and fails when a core package imports a forbidden package; `internal/domain` may import
  only the standard library. A package is core unless it is named in the test's `adapters` map, so a new
  package is checked by default. The allowlist of tolerated violations is empty and stays empty.

**Adding a module.** 1) Put its entities and errors in `internal/domain` (no tags). 2) Write the rules in
`internal/<module>` and declare in `ports.go` the repository and the other services it needs. 3) Implement
the repository in `storage/sqlite` (row struct in `rows.go`, a `<module>_repo.go` that resolves its
connection with `conn(ctx, db)`, a round-trip test) and add a migration if the schema changes. 4) Wire it in
`internal/app`. 5) If the phone needs it, add a DTO and a narrow interface in `api` and a golden file.
Fakes for the ports make the module testable without SQLite, tmux or git.

### Clocks and cancellation

- Lockout windows, the resource alert cooldown, confirmation-token expiry and approval expiry
  (`approvals.timeout_seconds`) are measured on the injected `domain.Clock`. In production that is
  `domain.SystemClock`: the wall clock in UTC, with no monotonic reading, so a system clock step shifts
  these windows. Most are minutes long (approvals default to 300 s); this was accepted.
- Audit entries, command history and the token lookup in `TokenStore.Verify` ignore request cancellation
  (`context.WithoutCancel`). A client that disconnects cannot drop a record, and its valid token is not
  counted as a failure.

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
   (SessionStart, UserPromptSubmit, Notification, PermissionRequest, PostToolUse,
   PostToolUseFailure, Stop, StopFailure, SessionEnd). Each hook runs `hostd hook`, which posts the event to the daemon on
   loopback with the task's hook token. The task's `provider_session_id` is stored only
   when a hook (or the headless log) reports it, because Claude can exit at its trust
   screen before the conversation exists; Resume without one starts the task again in a
   new session.
   Codex CLI gets the same hooks per launch as `-c hooks.<Event>=[…]` overrides (SessionStart,
   UserPromptSubmit, PostToolUse, PermissionRequest, Stop, SessionEnd; no Notification event).
   `~/.codex/config.toml` is never edited.
   A task's optional model and effort go on every launch and resume: Claude `--model` and
   `--effort`; Codex `-m` (after the subcommand) and `-c model_reasoning_effort="…"` beside the
   approval policy. hostd checks the effort against the provider's list and the shape of both
   values (no leading `-`, spaces or control characters); whether the model exists is up to
   the agent.
4. The monitor loop (2 s) checks each active session: dead pane → COMPLETED/FAILED by exit
   code; missing session → FAILED (lost) + `session.disconnected`; a running interactive task
   quiet for `agents.stall_alert_minutes` → `agent.stalled` alert, state unchanged.

A quick reply (`POST /tasks/{id}/reply`) moves a waiting task to RUNNING under the transition
lock before typing it, so a second reply from any phone is refused and every Inbox closes the
question; the agent's `UserPromptSubmit` then changes nothing. A reply that cannot be typed puts
the task back to WAITING_FOR_INPUT.

Client connections never change task state. Closing the app or losing the network leaves
agents running; reconnecting replays missed events from the client's cursor.

## Worktree lifecycle

**Launch** (a task that needs isolation, first launch):
1. **Start point** (`task.Manager.startPoint`): the task's `base_ref` (its "Branch from"), else
   `workspace.default_base_ref` (`origin/master`). A remote-tracking ref is fetched first
   (`workspace.Manager.FetchRef`) with the explicit refspec `+refs/heads/<b>:refs/remotes/<remote>/<b>` (so a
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
4. `workspace.Manager.CopyIncluded` copies the main checkout's `.worktreeinclude` files (see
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

**Git runner** (`internal/gitexec`, behind `workspace.GitRunner`): every git call, repository
health checks included, uses the same hardened runner: `core.fsmonitor=false`,
`--no-optional-locks`, literal pathspecs, every clean, smudge and process filter driver blanked,
`GIT_NO_LAZY_FETCH=1`, 64 MB output cap. Reads time out after 20 s; mutating calls (`worktree
add/remove/prune`, `update-ref`, the start-point fetch) come from `GitRunner.Mutator`, time out after
2 min and run with `core.hooksPath` set to `/dev/null` (see [security](security.md)). `workspace`
decides which commands run and with which extra settings; `gitexec` only runs them.

## Approvals

`PermissionRequest` hook → `approval.Manager.Create` (risk classified, expires after the
approval window) → task WAITING_FOR_APPROVAL → `agent.permission_requested` event and an
Inbox entry with Approve/Reject. A decision is accepted only if the request is pending,
not expired, matches the task, and a hook is still waiting; it is then returned to Claude
as `{"behavior":"allow"|"deny"}`. Claude shows its own prompt in the terminal **while** the
hook waits, and the first answer wins. With no answer in time, the hook returns nothing and
the terminal prompt stays; the Inbox entry then offers "Open terminal".

**Delivery rule.** Every call that closes a request (a decision, expiry, cancel, or an answer in
the terminal) first changes its row from pending. Only the call that changed it takes the waiter
and signals the hook: a decision value, a settled signal, or a closed channel for a cancel. A
decision that wins the write as the hook's timer fires is still delivered: the hook waits up to 2 s
(`lateDecisionGrace`) for that signal. The hook releases its waiter when it stops listening, so a
later decision finds no waiter and is refused. One window stays open: a decision that wins the write
at the instant the hook disconnects is recorded as delivered, since hostd cannot tell whether the
hook read it. A database failure on these paths is logged as an `approval: … failed` warning in
hostd's log; during a phone decision it answers `503` (nothing changed, try again).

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

## Check results

A check run has a `source`. Most come from what the agent reports (`agent`), so they are recorded, not
verified (see [security](security.md#observed-check-results)). A verify run (`hostd`) is the repository's
configured command, which hostd runs itself, so its result does not depend on the agent's report (see
**Verify runs** below).

**Sources**

| Provider | Read on | Source |
|---|---|---|
| Claude Code | `PostToolUse`, `PostToolUseFailure` | the Bash call in the hook payload: exit 0 (`PostToolUse`); `Exit code N` or `is_interrupt` (`PostToolUseFailure`) |
| Codex CLI | `PostToolUse`, `Stop` | new lines of the rollout file named by the hook's `transcript_path` (see below) |
| hostd (`source: hostd`) | `POST /api/v1/tasks/{id}/verify` | the exit status, duration and output of `workspace.repositories.<name>.verify.command`, run by hostd |

Not recorded: Claude calls that were denied, blocked or timed out, and calls with `run_in_background`.
`PostToolUseFailure` also moves the task, as `PostToolUse` does: an interrupt in the terminal of an
interactive Claude task with no approval pending sets WAITING_FOR_INPUT; any other failure sets RUNNING.

**Classifier** (`internal/check/classify.go`) recognises:

| Kind | Commands |
|---|---|
| test | `go test`, npm/pnpm/yarn `test` script, `make test`, `pytest`, `python -m pytest`, `cargo test`, Maven and Gradle test goals |
| build | `go build`, npm/pnpm/yarn `build` script, `make build`, `cargo build`, `tsc`, Maven and Gradle build goals |
| lint | `go vet`, npm/pnpm/yarn `lint` script, `golangci-lint` |

For tasks created with a registered repository, `workspace.repositories.<name>.checks`
adds up to 10 entries, each with a `command` (1–200 characters) and a `kind` (`test`, `build` or
`lint`). Built-ins take priority, then the first matching entry wins. After the usual prefix
stripping (for example, `env CI=yes`), the command must match exactly or be followed by a space
and arguments. A leading `./` on either side is ignored. For example, `scripts/gate.sh` matches
`./scripts/gate.sh full` but neither `scripts/gate.sh-old` nor `bash scripts/gate.sh`.

Only the last recognised command in a line is taken. Its result is `pass` or `fail` only when it is the
line's last statement, not piped or backgrounded, preceded only by `cd …` or plain env assignments joined
by `&&` or newlines, and no loop or conditional appears anywhere. Otherwise the result is `unknown`, and
`exit_code` is null. When a `cd` precedes the check, a non-zero status is also `unknown`: it may be the
`cd`'s, with the check never run (a passing status is still `pass`). An interrupted run is `interrupted`
whatever the shape. Env prefixes and redirections
are dropped from the stored text. Unrecognised commands are omitted.

The task prompt asks agents to run each check they report as a command of its own (no pipe, no chain,
long output to a temporary file outside the repository), so that its result can be recorded. Nothing
depends on them doing so: a recognised check that is piped or chained is still recorded, usually as
`unknown`. A failed check whose output went to a file has its result but no stored output to show.

**Storage** (`check_runs`, `migrations/0008_check_runs.sql`; `source` from `0011_check_run_source.sql`)
- One row per provider item, so a run read again from a transcript is not stored twice. At most 50 rows per
  task; the oldest are dropped. `source` is `agent` for these rows and for every row stored before
  migration `0011`; `hostd` for verify runs, whose `ref` is `hostd:<run id>` and `session_id` empty.
- The check list keeps the newest run per `source`, `kind` and `check`, so a hostd run and an agent run of
  the same command are separate entries.
- Output tail only for `fail` and `interrupted`: `security.Redact`, last 2,000 characters.
- A Codex run whose `cwd` is outside the task's work tree is not stored. The Claude reader sets no `cwd`, so
  this check does not apply to Claude runs.
- Each stored row publishes `check.recorded` (info), with `source` in its payload. It creates no Inbox item
  and no push.

**Codex rollout read** (`internal/agent/codex/rollout.go`)
- Path: `transcript_path` comes from the agent's hook payload, so it is checked. It must resolve (symlinks
  followed) to a regular `rollout-*.jsonl` file under `$CODEX_HOME/sessions` (default `~/.codex/sessions`),
  opened with `O_NOFOLLOW|O_NONBLOCK`.
- Offset: hostd keeps a byte offset per task and path, in memory. An unknown offset (first read, or after a
  restart) reads only the last 4 MB. Each read is at most 4 MB; a line over 1 MB is skipped; a partial last
  line is read on the next call.
- Format: Codex's internal rollout (verified with codex-cli 0.174.0): an `event_msg` whose payload is
  `item_completed` with a `CommandExecution` item. Only `completed` or `failed` items with an exit code
  become runs. This format is not public; the reader's tests pin it.
- Gate result: no rollout item can be matched to the hook that triggered the read (spike report
  `plans/261207-1609-observed-check-results/reports/spike-261207-1700-check-run-gate-report.md`). Codex rows
  never get a fingerprint, so their `stale` is always `null`.
- Best effort: Codex does not write a `CommandExecution` item for every command it runs. On 2026-12-07,
  3 of 27 single-command `exec` calls in local rollouts (05–07 Dec) had no item, so those commands do not
  appear in Checks. The `exec` tool call and its output also carry the command and exit code, but reading
  them would mean parsing a second internal format and de-duplicating against items written later, so it
  is not done unless the gap proves to matter in practice.

**Fingerprint** (`internal/workspace/fingerprint.go`)
- A Claude run gets a fingerprint taken when its hook arrives, if the work tree is known. The Claude reader
  takes the hook's arrival as the run's finish time, so the 30 s window in the code never excludes it. The
  recorded HEAD is the commit checked out then, or the empty tree in a repository with no commits.
- The fingerprint covers every path that differs from that HEAD (tracked, staged or not) and every untracked,
  non-ignored file, each with its mode and content. Staging or committing the same content keeps the same
  fingerprint, so `git add` or a commit does not make a check stale.
- `GET /api/v1/tasks/{id}/checks` recomputes the fingerprint against the same recorded HEAD. `stale` is `true`
  when it differs.
- Limits: 3 s in all (the hook client waits 5 s); more than 2,000 changed paths gives no fingerprint; a file
  over 1 MB counts by size and mtime.

**Verify runs** (`internal/task/verify.go`, adapter `internal/checkexec`)
- `POST /api/v1/tasks/{id}/verify` (see [API](api.md#verify)). Allowed when no agent turn can be running
  (WAITING_FOR_INPUT, COMPLETED, FAILED, CANCELLED), the task was created with a registered repository that
  has `workspace.repositories.<name>.verify`, its work tree is live (the working directory exists in a git
  repository; a worktree hostd removed is not), and no run of the task is in progress (in memory, under the
  task manager's lock). Otherwise `ErrInvalidState` (409). The command comes from the configuration only.
- Before the command starts, hostd takes the work tree's HEAD and fingerprint, as for a Claude run. The
  command runs at the top of the work tree through the `task.CheckRunner` port: `/bin/sh -c`, its own process
  group, stdin from `/dev/null`, the allowlisted environment, the last 64 KB of stdout and stderr kept. It does
  not use tmux or the `SessionRunner` (the monitor reads a task's tmux session as the agent's), does not type
  into the agent's session, and does not go through the hook endpoint.
- When it ends: exit 0 → `pass`, else `fail` with the exit code (128 + n for a signal it did not get from
  hostd). At `timeout_seconds` the whole group is killed: `interrupted`, no exit code. After a normal exit the
  group is killed too, so a background process the command started does not outlive it. `fail` and
  `interrupted` keep the redacted last 2,000 characters of output; an interrupted run's last line says why.
- The task sheet offers the run as its `verify` action ("Run check"), from the same rules
  (`Lifecycle.VerifyAction`), and as a disabled "Check running…" while a run is in progress. Only a
  worktree being changed is left out there: reading it waits for the launch lock, so the tap gets the `409`.
  The web app marks each check row "run by hostd" or "reported by agent" and redraws the sheet when the
  run's `check.recorded` arrives.
- While a run is in progress, removing the task's worktree (archive with removal, `worktree/remove`, the
  auto-archive) is refused. The agent is not held back: a reply or resume may start a turn, and the
  fingerprint then marks the result stale.
- hostd stopping: `Manager.Run` returns only after it has killed each running group and stored the run as
  `interrupted` (`app.Serve` waits for it before closing the database). A hostd that could not do that
  (killed, crashed, power loss) left `<tasks dir>/<task id>/verify.json`, written when the command started
  with the run's facts and the group's id and leader start time. The next hostd settles it in `RecoverVerifies`,
  which `app.Serve` calls only once it has bound its port (the port is the single-instance lock: a second
  hostd started by mistake fails to bind and leaves the running one's commands alone). It kills the group if
  its leader is still that process (same id and start time; a reused id has another start time), stores the
  run as `interrupted`, audits `task.verify_interrupted` and removes the file.

## Task changes

- `GET /api/v1/tasks/{id}/diff` lists the changed files (one request on every sheet open); `?path=` returns one
  file's unified patch, redacted and cut at 256 KB. The server sends git's patch as it is.
- The app draws it (`patchToHtml` in `app.js`): git's file header becomes short notes (new or deleted file,
  "renamed from", mode change), each hunk starts with `⋯ line N · <function context>`, added and context
  lines show their new line number, removed lines their old one. Every line goes through `esc()`. The diff
  scrolls with the sheet, long lines wrap, and the open file's row stays on top while its diff scrolls.
- Lock and generated files are recognised by path only (`isGenerated`: `go.sum`, `*.lock`,
  `package-lock.json`, `pnpm-lock.yaml`, `*.min.js`, `*.min.css`, `*.map`, `*.pb.go`, `*_gen.go`, `*.gen.*`)
  and listed last, folded under one row. Each open diff but the last file's ends with "Next file".
- Each file diff read is audited as `task.diff_view` (target the task, detail `path=<path>`); refused paths
  and the file list are not, since the list loads on every sheet open.

## Restart recovery

On start: pending approvals are expired (their hooks are gone), then every active task is
checked against tmux. Live pane → kept and counted as re-attached (verified); dead pane →
finished by exit code; missing session → FAILED "unrecoverable after daemon restart".
QUEUED tasks start when slots are free. Nothing is re-run automatically.

## Events

`event.Bus.Publish` runs one transaction: it stores the event (global `seq`, per-session
`session_seq`), then runs its projectors (`event.Projector`; the Inbox projector writes the
derived notification). If any step fails, the event and its notification roll back. Live
fan-out runs only after the outermost commit. Inside an outer transaction it waits for that
commit and is dropped on rollback. Slow subscribers are marked lagged and catch up from the
database. See [api.md](api.md#websocket) for the protocol.

## Alerts and Web Push

`notification.Alerts` is the one loop that turns attention events into outbound alerts. It
reads the bus as a subscriber (never inside the event transaction) and handles only the types
in `pushTypes`: approval and permission prompts, waiting for input, completed, failed, and a
failed copy of local files into a worktree.

```text
event.Bus ── Alerts (one event at a time, in order)
               │  Compose: task title + fixed text; excerpt only where enabled
               ▼
           WebPush.Send ── one goroutine per subscribed phone; one 15 s deadline per event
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
  It is created on first start with push enabled (`webpush.LoadOrCreateKey`, stored through
  `sqlite.VAPIDKeyRepo`).
- `notification.Subscriptions.Prune` deletes rows with another `key_hash`, or whose token is revoked or
  missing (SQL in `storage/sqlite/push_subscription_repo.go`). It runs at startup and before every send. A token keeps at most 10 rows; registering an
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
application_settings, audit_logs, client_tokens, push_subscriptions, check_runs, schema_migrations. Migrations are embedded
SQL files in `migrations/`, applied in order once. `tasks.base_commit` was added by
migration `0002_task_base_commit.sql`; tasks recorded before it keep an empty value.
`tasks.worktree_removed_at` was added by `0004_task_worktree_removed.sql` (null while the worktree
is present). `push_subscriptions` was added by `0005_push_subscriptions.sql`. `check_runs` was added by
`0008_check_runs.sql`.

## Extension points

`agent.Provider` (new agents), `command.Command` (new tools, e.g. GitLab), `event.Projector`
(derived Inbox entries), `resource.Counter` (`internal/resource/ports.go`). Outbound alerts are added as `notification.Sender`
implementations, tried in order by the alert loop (see [Alerts and Web Push](#alerts-and-web-push));
`webhook.Webhook` is the Teams fallback, wired in `internal/app/app.go`. Multi-host, cloud sync, PostgreSQL and a push relay of hostd's own are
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
- An interactive Claude session's tokens also include the transcripts of the subagents it
  started (`<session>/subagents/`, workflow agents in folders below it; Claude Code's internal
  layout, checked with 2.1.334). An unknown layout gives the session's own numbers, and a
  subagent file outside `~/.claude` or unreadable is left out. `source_file` stays the session
  transcript. A background subagent that ends after the session's last hook is counted on the
  next `Stop`, `SessionEnd` or resume. Headless runs still take the result line, not checked
  for subagents.
- Claude Code writes a turn's last message to the transcript just after the `Stop` hook
  fires (seen with 2.1.334), so a task waiting for input can show slightly fewer tokens than
  it spent; the next `Stop`, `SessionEnd` or exit reads the rest.
- Claude's workspace-trust prompt (first run in a new folder) appears before hooks load,
  so it must be answered in the Terminal tab.
- Startup screens that no hook can report (Claude's workspace trust; Codex's hook trust and
  folder trust) are recognised by text on the visible pane (`PromptDetector`), checked on each
  poll only for interactive tasks, only until the first hook arrives and only in the first
  2 minutes after launch (or while one is announced). The task moves to WAITING_FOR_APPROVAL
  with an `agent.permission_requested` event (payload `terminal_prompt`, no approval id, so the
  Inbox offers Open terminal), and back to RUNNING when the screen clears or a hook arrives.
  It is the only screen reading that changes task state; task state otherwise comes from hooks.
- Quiet task alert (`agents.stall_alert_minutes`, `internal/task/stall.go`): an interactive
  RUNNING task with no hook for that long (counted from hostd's start at the earliest) has its
  visible pane captured on each poll and compared, as a SHA-256 hash kept in memory, with the
  previous capture. The same screen twice publishes one `agent.stalled` (Inbox item with Open
  terminal, alerted like waiting for input) and leaves the state alone. A new hook (it moves
  `last_activity_at`) or a changed screen that then stays for the quiet time arms it again.
- Interactive Codex sessions report tokens, the model and the plan limits through the rollout
  file their hooks name (the last `token_count` event, read from the file's last 4 MB, verified
  with codex-cli 0.177.3); headless `codex exec` reports tokens only. Codex reports no cost.
- Usage is stored per task session and model (`agent_usage.model`), with the transcript or
  rollout file the cumulative counts came from (`agent_usage.source_file`, empty for headless
  runs): a resumed session's rows replace the rows of earlier sessions of the task that read the
  same file, so a resume is not counted twice. Rows stored before models were
  kept are split by model once at start when the session's Claude transcript still holds exactly
  their numbers; the others stay `unknown`. Plan limits are kept per provider and window in
  `application_settings` (`usage.limits.<provider>`), newest reading wins.
- Plan limits are also read every minute from what the agents keep on disk, so they show before
  any task runs (read only, no network, no sign-in token): Claude Code's last fetched usage in
  `~/.claude.json` (`cachedUsageUtilization`, only when it belongs to the signed-in account;
  observed at its `fetchedAtMs`, which Claude Code refreshes when it reads the usage, not on
  every request), the status line file of Claude sessions hostd did not start
  (`<data_dir>/claude-statusline-limits.json`, written by `hostd statusline --limits-file` after
  each reply when it is the owner's global status line) and the newest Codex rollout under
  `$CODEX_HOME/sessions`. Each window keeps the newest reading across sources. These are internal
  formats (Claude Code 2.1.334, codex-cli 0.177.3): an unknown shape gives no reading, not an
  error. The in-process sandbox reads them too, into its own temporary database.
- Every `agents.plan_limit_refresh_minutes` (default 5, 0 = off; off in the sandbox) hostd also
  asks the agents' CLIs for the account's current limits, so a window that reset with no session
  since still shows: `claude -p /usage --no-session-persistence --restricted --strict-mcp-config`
  in `<data_dir>/usage-probe` (a local command: no model turn, no transcript, no user hooks;
  Claude Code fetches the usage with its own sign-in and rewrites `~/.claude.json`, which the
  reader above then takes; a result that shows a model turn turns the refresh off until restart)
  and `codex app-server` → `account/rateLimits/read` (Codex's IDE protocol; observed now).
  hostd never reads or refreshes either agent's tokens.
- The agent cards' token tiles cover the whole Mac (`agents.usage_from_all_sessions`, default on,
  off in the sandbox): every minute hostd lists Claude's transcripts and Codex's rollouts and
  re-reads only files whose time or size changed (the first pass reads all of them, ~2 s for
  ~900 MB), splitting each file's tokens by host-local day. The days live in memory only;
  task rows (`agent_usage`) still back each task's own usage and the `GET /usage` totals.
- Task diffs: tasks without a worktree work in the repository itself, so their diff includes
  changes made outside the task. A single line longer than 256 KB is dropped when a patch is
  cut. Files inside a nested git repository are not listed. Redaction turns a multi-line private
  key block into one `[REDACTED]` line, so the app's line numbers after it are lower than git's
  (and a block spanning two hunks hides the hunk row between them).
- Worktrees share ports, databases and credentials with the main checkout. Copied local files are
  copies, not isolation.
- A `worktree add` killed by its 2-minute timeout can leave an `agent/<id>` branch the database
  does not know; a re-launch then fails because the branch exists, and it must be deleted by hand
  (deferred, see [roadmap](project-roadmap.md)).
- Codex hooks run only after the one-time "Hooks need review" trust (see
  [install.md](install.md#codex-cli-optional)); until then the startup-screen check above is
  what alerts you. Headless `codex exec` skips untrusted hooks silently.
- Check results are what the agent reported. They cover built-in and repository-defined commands. Codex results are
  best effort: they never carry staleness (`stale` is `null`), and about one Codex command in nine has no
  rollout item and is missing (see [Check results](#check-results)).

# REST and WebSocket API (v1)

Base: `http(s)://HOST:PORT`. Every `/api/v1` route except hooks and the stream needs
`Authorization: Bearer pat_…`. Errors are `{"error": "..."}` with these codes:
400 invalid input · 401 auth · 403 disabled by config · 404 not found · 409 conflict/state/duplicate ·
410 expired · 412 bad confirmation · 421 unknown `Host` · 422 invalid command parameters ·
429 bad token from a locked-out address (a valid token still works) · 501 unsupported by provider ·
503 approval or task store unavailable (nothing changed; try again; a missing task is still 404).
Every route, `/health`, hooks, the stream and the web files included, answers `421`
`{error, code: "host_not_allowed"}` unless `Host` is `localhost`, `127.0.0.1`, `[::1]`, the bind
address, or the host of `notifications.app_url` or `server.allowed_origins` (any port).

Transport: JSON, the web files and the manifest are gzip-compressed when the request sends
`Accept-Encoding: gzip` (`Vary: Accept-Encoding` is added next to any CORS `Vary: Origin`). Never
compressed: WebSocket upgrades, `Range` requests, 204/206/304, `/api/v1/hooks/*`,
`/sessions/{id}/output` and `/tasks/{id}/diff` (see [security](security.md#network-exposure)).
The web files keep `Cache-Control: no-cache` and carry a weak content-hash `ETag`, so a reload
with `If-None-Match` answers `304` with no body until hostd is rebuilt.

## Host
| Method | Path | Notes |
|---|---|---|
| GET | `/health` | no auth; `{status, version, time}` |
| GET | `/api/v1/auth/check` | validates the token |
| GET | `/api/v1/host/status` | hostname, heartbeat, uptime, tmux, task counts, unread, pending approvals, latest event seq, `keep_awake {enabled, active}` |
| GET | `/api/v1/host/resources?hours=1` | current sample, history, usage totals |
| PUT | `/api/v1/host/thresholds` | `{cpu_percent, memory_percent, disk_percent}` |
| GET | `/api/v1/host/ssh` | SSH username, port, host key fingerprints, tmux socket |

## Providers and repositories
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/providers` | capabilities + availability for claude, codex (and mock if enabled). `model`: whether a task may name a model for this provider; `efforts`: the reasoning-effort values a task may choose (`[]` = none). Claude: `low, medium, high, xhigh, max` (the levels `claude --help` lists for `--effort`, Claude Code 2.1.334). Codex: `low, medium, high, xhigh, max, ultra, persistent` (`codex --help` lists none; these are the `supported_reasoning_levels` in the model catalog of codex-cli 0.177.3, `codex debug models`; not every model takes every level) |
| GET | `/api/v1/providers/{id}/capabilities` | |
| GET | `/api/v1/repositories` | plus `allowed_roots`, `default_isolation`, `default_base_ref`. Each repository has `isolation`: what a task in it gets when it does not choose (its `workspace.repositories` override, else `default_isolation`), and `base_ref`: where its new worktree starts when the task gives no `branch_from` (its `workspace.repositories` `base_ref`, else `default_base_ref`; `""` = the main checkout's HEAD) |
| POST | `/api/v1/repositories` | `{path, name?}` — must be a git repo inside an allowed root |

## Tasks
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/tasks?active=1&archived=1&status=` | `{tasks, last_replies}`. Each task (here and in the task detail) also has `repo_name` (the registered repository's name, else the folder name of `repo_path`/`working_dir`; absent when there is neither) and `worktree_live` (it has a worktree hostd has not removed); `worktree_live` is on every task response. `last_replies` maps a listed task's id to the agent's newest stored reply (the detail of its latest `agent.waiting_for_input` notification, already redacted), cut to 280 characters with `…`; tasks without one are absent. Omitted if it cannot be read (the list still returns) |
| POST | `/api/v1/tasks` | `{title, description, acceptance_criteria, provider, category, mode: interactive|headless, repository_id | working_dir, isolation: auto|worktree|none, branch_from, model, effort, start}`. `acceptance_criteria` is optional: an array of at most 10 strings; in each, control characters (newlines and tabs included) become spaces and the ends are trimmed, and the result must be 1 to 300 characters. Anything else (more than 10, an empty or longer string, a value that is not an array of strings) is a `400`. They are fixed when the task is created, like the title and description: no route edits them. Each new session gets them in its prompt as a numbered "Acceptance criteria" list after the description, and the hand-off instruction gets one more line asking, for each number, met, not met or not checked, with the check that shows it; hostd does not read the answer. That is the first launch and a restart (`POST /resume` without a `provider_session_id`). A resumed conversation (`POST /resume` with one) gets no new prompt, so it has the criteria only in its own earlier context. Without criteria the prompt is unchanged. `isolation` is optional: omitted, it is the repository's `workspace.repositories` override, else `workspace.default_isolation` (`worktree` by default; outside a git repository a `worktree` default becomes `auto`). `branch_from` is where a new worktree starts: a local branch, a remote-tracking ref (`origin/…`) or a commit. At most 200 characters, no spaces, no leading `-`. It needs `worktree` isolation (else `400`) and must resolve in the local repository when the task is created (else `400`); a remote-tracking ref is fetched at launch. Omitted, the start is the repository's `base_ref` (see `GET /api/v1/repositories`), else `workspace.default_base_ref`. `model` and `effort` are optional (`""` = the agent's own default): at most 100 characters each, no spaces or control characters, no leading `-` (surrounding spaces are trimmed), else `400`. `model` needs a provider whose `model` is `true`; `effort` must be one of the provider's `efforts`, else `400` naming the provider and the allowed values. They are passed to the agent at launch and again at every resume (Claude `--model`, `--effort`; Codex `-m`, `-c model_reasoning_effort="…"`), each as one argv element, never through a shell. hostd does not check that the model exists: the agent decides. Returns `201` with the task, whose `base_ref` is the requested `branch_from` (`""` = the repository's or the configured default), whose `model` and `effort` are the stored choices and whose `acceptance_criteria` are the cleaned list (`[]` = none; every task response has it) |
| GET | `/api/v1/tasks/{id}` | task, live session, approvals, notifications, usage, events (the task's newest 200, in ascending seq), `actions` and `can_reply`. `actions: [{id, label, disabled?}]` are the task sheet's buttons in display order: `start` (CREATED), `complete` "Mark done" (WAITING_FOR_INPUT), `verify` "Run check" (`POST /verify` would start a run: see [Verify](#verify); a worktree being changed by an archive, removal or launch is not seen here and is still a `409`) or, while a run of the task is in progress, `verify` "Check running…" with `disabled: true`, `cancel` (not ended), `resume` "Resume session" (ended with a provider session) or `restart` "Restart" (ended without one; both `POST /resume`), `open_terminal` (has a session), `archive` (ended, not archived), `remove_worktree` (ended, worktree live). `can_reply`: interactive, WAITING_FOR_INPUT and `terminal.web_input_enabled`. The task's `base_commit` is the start of its diff: the commit its worktree started at, or the working-tree HEAD at first launch when no worktree was made (empty tree when the repo has no commits); resume keeps it; empty for tasks recorded before it existed. `base_ref` is the start point requested with `branch_from` (see [Start point](#start-point)) |
| GET | `/api/v1/tasks/{id}/diff` | what the task changed since its base: `{base, base_source: task_start|branch_start|head, isolated, guarded_count, guarded_removed_count, files[{path, old_path, guarded, guarded_kind, status, additions, deletions, binary, truncated}], truncated, note}`. Covers commits after base, uncommitted tracked changes and non-ignored untracked files; max 500 files. `status`: added, modified, deleted, renamed, copied, type_changed, untracked. `base_source` `branch_start` and `head` are the fallbacks for older tasks (see note). `410` working dir gone, `409` not a git repo |
| GET | `/api/v1/tasks/{id}/diff?path=P` | `{path, patch, binary, truncated}` for one changed file; `404` when P is not in the file list (including non-local paths). Patch is redacted and cut at 256 KB on a line boundary; binary files have no patch. Each served file is audited as `task.diff_view` with its path. A redacted multi-line private key becomes one line, so lines after it shift |
| GET | `/api/v1/tasks/{id}/checks` | test, build and lint runs in the task's work tree: those the agent ran, as its hooks or transcript reported them (`source: agent`, recorded, not verified), and the verify runs hostd ran itself (`source: hostd`); see [Checks](#checks) |
| POST | `/api/v1/tasks/{id}/verify` | hostd runs the task's repository's configured verify command itself in the task's work tree; `202` once it runs. No body, `{}` or `null`; any field is a `400`, and a `command` field is refused by name: the command comes only from the configuration. See [Verify](#verify) |
| POST | `/api/v1/tasks/{id}/start` | CREATED → RUNNING (or QUEUED when slots are full) |
| POST | `/api/v1/tasks/{id}/cancel` | Ctrl+C, then the session is closed after 3 s |
| POST | `/api/v1/tasks/{id}/complete` | "Mark done": WAITING_FOR_INPUT → COMPLETED (`marked done by user`), session closed as on cancel; other states `409` |
| POST | `/api/v1/tasks/{id}/reply` | body `{text}`. Types the text plus Enter into the task's session. Only for an interactive task in WAITING_FOR_INPUT, else `409` with `{error, status}`. `text` is 1–2,000 characters after trimming (`400` otherwise); control characters (newlines, Tab, Esc) become spaces, so it is one line. `403` when `terminal.web_input_enabled` is off. `200 {sent: true}`. The task moves to RUNNING ("reply sent", a `task.status_changed` event) before the text is typed, under the task's transition lock, so a second reply from any device gets `409`; if the text cannot be typed it goes back to WAITING_FOR_INPUT ("reply not delivered") and the error is returned. Marks the task's unread `agent.waiting_for_input` notifications read. Audited as `task.reply` with the length only |
| POST | `/api/v1/tasks/{id}/resume` | finished task → new terminal session. With a `provider_session_id` the conversation is resumed; without one (the agent never started a conversation) the task is started again with its original prompt. `provider_session_id` is only set once the agent's first hook (or headless log) confirms the session. A removed worktree is recreated at the same path first: from its branch, or as a new branch of the same name at `base_commit`; `.worktreeinclude` files are copied again and `worktree_removed_at` is cleared. A branch checked out in another worktree is refused |
| POST | `/api/v1/tasks/{id}/archive` | finished tasks only. Optional body `{remove_worktree, loss_hash, keep_worktree}`; empty body = archive as before. Response: task JSON plus `worktree {removed, kept_reason?, branch_deleted, branch_reason?}` (omitted for a task without a worktree). See [Worktree removal](#worktree-removal) |
| GET | `/api/v1/tasks/{id}/worktree` | preview of removing the worktree: `{exists, path, branch, blockers[{kind, message, paths?}], losses[{path, kind, files, bytes, commits?}], branch_action: delete|keep, branch_reason?, loss_hash}`. Read-only. Finished tasks only, `409` otherwise |
| POST | `/api/v1/tasks/{id}/worktree/remove` | body `{loss_hash?}`. Removes the worktree a finished task kept, under the archive rules. An empty `loss_hash` means "only if nothing would be lost". `409` with no worktree, when blocked, or when the list changed (`409` with `{error, preview}` for the last two). Response: task JSON plus `worktree` as for archive |

### Worktree removal
Removal never moves files and never forces git. Losses are ignored files that would be deleted
(they differ from, or are missing in, the main checkout); blockers are uncommitted files, commits
only on a detached HEAD, or a folder that is not a registered worktree of the repository.
`loss_hash` identifies the exact loss list; the server recomputes it right before removal.

Archive body: `{"remove_worktree": true, "loss_hash": "<loss_hash from GET …/worktree>", "keep_worktree": false}`

| Worktree state | Body | Result |
|---|---|---|
| No worktree, or already removed | any | archived; no `worktree` key |
| Any | `keep_worktree: true` | archived, worktree kept (`kept_reason: user_choice`) |
| Blockers | any | archived, worktree kept (`kept_reason: blockers`) |
| No losses | empty, or `remove_worktree: true` | worktree removed |
| Losses | empty, or `remove_worktree: false` | archived, worktree kept (`kept_reason: unconfirmed_losses`) |
| Losses | `remove_worktree: true` and current `loss_hash` | worktree removed |
| Losses | `remove_worktree: true`, stale or missing `loss_hash` | `409 {error, preview}`; task **not** archived, nothing removed |
| git fails | any | archived, worktree kept (`kept_reason: error`), retry with `worktree/remove` |

- A removed worktree sets `worktree_removed_at` on the task (`null` while the worktree is present).
  When the branch `agent/<id>` holds nothing beyond the task's start (tip and every reflog entry
  equal `base_commit`, no other worktree has it checked out), it is deleted too:
  `branch_deleted: true`; otherwise it is kept with `branch_reason`. Tasks without `base_commit`
  keep their branch.
- A worktree kept for blockers, unconfirmed losses or a git error adds one Inbox item,
  `worktree.warning` with `kind: worktree_kept`, listing the reasons (redacted). It sends no alert, to
  phones or the webhook. A worktree kept with `keep_worktree: true` adds no item.
- `POST /worktree/remove` and archive are refused with `409` while another start, resume, archive or
  removal is changing the same task's worktree (`worktree is being changed`), or while a verify run is in
  progress in it (`a verify run is in progress`); retry shortly. Archive with `keep_worktree: true` is not
  refused.

### Start point
A new worktree starts at a commit chosen when the task launches: `branch_from` if given, else the
task's repository's `workspace.repositories.<name>.base_ref` (only for a task created with
`repository_id`), else `workspace.default_base_ref` (`origin/master`). The commit becomes the task's
`base_commit`. A repository's `base_ref` is validated and handled like `default_base_ref`.

| Case at launch | Result |
|---|---|
| Start point is a remote-tracking ref | fetched first: non-interactive, ssh in batch mode, 30 s at most; `<remote>/HEAD` is refused (name the branch) |
| The fetch fails (no VPN, timeout, auth) | starts from the local ref; `worktree.warning` `base_fetch` |
| Configured ref (the repository's or the default) missing in the repository | starts from the main checkout's HEAD; `worktree.warning` `base_ref_missing` |
| `branch_from` no longer resolves | launch fails: task `FAILED`, reason `launch failed: …` |

`worktree.warning` items are Inbox entries only; they send no phone or webhook alert, except
`include_copy`. `detail` is redacted, at most 50 lines.

| `worktree.warning` `kind` | Meaning |
|---|---|
| `include_copy` | some `.worktreeinclude` files were not copied into the new worktree (also sent as an alert) |
| `base_fetch` | the start point could not be fetched; the local copy was used. `detail` gives the reason, the commit used and when the local ref last moved |
| `base_ref_missing` | the configured start point (the repository's or the default) does not exist here; the worktree started from HEAD. `detail` says so |
| `worktree_kept` | an archived task's worktree was kept (see [Worktree removal](#worktree-removal)) |

### Checks
A check comes from one of two sources. `agent`: what the agent's hooks or transcript reported, the
test, build and lint commands it ran. Those are recorded, not verified: the agent holds the hook token
and could post anything (see [security](security.md#observed-check-results)). `hostd`: a verify run,
the repository's configured command, which hostd ran itself in the task's work tree (see [Verify](#verify)).

```json
{"session_id": "…", "session_live": true, "verify": {"check": "scripts/gate.sh fast", "running": false}, "checks": [
  {"source": "hostd", "kind": "test", "check": "scripts/gate.sh fast", "result": "pass", "exit_code": 0,
   "duration_ms": 41000, "observed_at": "…", "session_id": "", "stale": false},
  {"source": "agent", "kind": "test", "check": "go test ./...", "result": "pass", "exit_code": 0, "duration_ms": 1200,
   "observed_at": "…", "session_id": "…", "stale": false},
  {"source": "agent", "kind": "build", "check": "go build ./...", "result": "fail", "exit_code": 1, "duration_ms": 900,
   "observed_at": "…", "session_id": "…", "stale": true, "output_tail": "./main.go:12:2: undefined: foo"}
]}
```

| Field | Notes |
|---|---|
| `checks` | newest first: the newest run of each `source`, `kind` and `check`, at most 5; `[]` when none. A hostd run and an agent run of the same command are separate entries |
| `source` | `agent` (reported by the agent; every run stored before verify runs existed) or `hostd` (run by hostd) |
| `kind` | `test`, `build` or `lint`. A hostd run takes the kind the classifier (with the repository's `checks`) gives its command, else `test` |
| `check` | agent: the command without leading env assignments or redirections; a secret-named `key=value` argument shows as `key=[REDACTED]`; redacted, at most 200 characters. hostd: the configured command, redacted |
| `result` | `pass` or `fail` (the check's own exit status); `unknown` (agent only: the check ran, but its status is not the check's, see [architecture](architecture.md#check-results)); `interrupted` (a hostd run: its timeout passed, or hostd stopped while it ran) |
| `exit_code` | `null` unless the exit code belongs to the check (`pass`, `fail`). A hostd run ended by a signal it did not get from hostd has `128 + signal` |
| `session_id` | the hostd session the run happened in (also top level: the task's session); `""` for a hostd run, which runs in no session |
| `session_live` | top level: whether the task's session is alive |
| `verify` | top level: the task's repository's verify command (`check`, redacted) and whether a run is in progress (`running`); `null` when the task has none |
| `observed_at` | agent: the provider's finish time, kept between task creation and now. hostd: when the run ended |
| `stale` | `true` when the work tree differs from the state at the run, `false` when it matches; `null` when unknown (Codex runs, which never get a fingerprint; a run whose fingerprint could not be taken in time or was over its limits; or a work tree that is gone). A hostd run's state is taken when it starts |
| `output_tail` | last 2,000 characters, redacted; only on `fail` and `interrupted`. An interrupted hostd run ends with a `[hostd: …]` line saying why |

`404` for an unknown task. A task whose work tree is gone still gets `200`, with every `stale` `null`.

### Verify
`POST /api/v1/tasks/{id}/verify` runs `workspace.repositories.<name>.verify.command`, set in the
configuration file only, for a task created with that registered repository. hostd runs it itself
(see [security](security.md#verify-runs)), so its result does not depend on the agent's report.

```json
{"id": "…", "task_id": "…", "source": "hostd", "kind": "test", "check": "scripts/gate.sh fast",
 "timeout_seconds": 600, "started_at": "…"}
```

| Case | Answer |
|---|---|
| Task is WAITING_FOR_INPUT, COMPLETED, FAILED or CANCELLED, has a live work tree, and its repository has a verify command | `202` with the run above; the command runs with `/bin/sh -c` at the top of the task's work tree |
| Any other status (CREATED, QUEUED, RUNNING, WAITING_FOR_APPROVAL: an agent turn may be running) | `409` |
| Task not created with a registered repository, or its repository has no `verify` | `409` |
| A run of this task is already in progress | `409` |
| Work tree gone, worktree removed by hostd, or being changed by an archive, removal or launch | `409` |
| Body with any field (`command`, `timeout_seconds`, …) or not a JSON object | `400` |
| Unknown task | `404` |
| The command could not start (no `/bin/sh`, no process slot, the folder vanished) | `500`; nothing is stored or audited |

- The result is stored as a check with `source: hostd` and announced by `check.recorded`: `pass` or `fail`
  with the exit code, the duration, the work tree's HEAD and fingerprint taken at the start (so `stale`
  works as for agent runs), and on `fail` or `interrupted` the redacted end of its output (stdout and
  stderr together). `observed_at` is when the run ended (for a run settled at the next start, when it
  was settled). The fingerprint is taken before the command runs: a command that writes files git does
  not ignore (a coverage report, generated code) shows its own result as stale; ignore such files.
- At `timeout_seconds` (default 600, 10–3600) the whole process group is killed and the run is
  `interrupted`. When hostd stops, a run in progress is killed the same way and stored as `interrupted`
  before hostd exits. If hostd could not do that (killed, crashed), the next hostd stores the run as
  `interrupted` once it holds its port (a second hostd that fails to bind it leaves the run alone), and
  first kills the process group if its leader is still running; members whose leader already ended are
  not found.
- Each run is audited as `task.verify` with the client as actor (detail: run id, command, timeout). A run
  settled at the next start is audited as `task.verify_interrupted` with actor `hostd`.
- The task sheet's `verify` action follows these rules (see `GET /api/v1/tasks/{id}`), and the web app
  redraws the sheet when the run's `check.recorded` event arrives.
- The agent's state is not changed: an agent may start a new turn (reply, resume) while a run is in
  progress; the stored fingerprint then shows the result as stale.

### Guarded files in task diffs

Set `workspace.repositories.<name>.guarded_paths` to up to 20 glob strings. The default
is empty. Like checks, these rules apply only when the task selected that registered
repository. Sharing its working directory alone does not select it.

Hostd matches the entire case-sensitive, repository-relative path in memory. It never
passes patterns to Git. Separate components with `/`. Within a component Go's
`path.Match` rules apply, including `*` for zero or more characters, `?` for one,
`[a-z]` for a range and backslash for escaping. A whole `**` component matches zero
or more components, so `**/*_test.go` includes root and nested tests. Spaces are literal,
as in `scripts/run tests.sh`. A pattern matching nothing is valid. Blank patterns,
empty components, `.`, `..` and malformed globs stop startup with the repository name.

The list includes `guarded: true` on matching modified, deleted, renamed or type-changed
files. Either rename path counts. Added, copied and untracked files never qualify.
`guarded_count` counts marked files once each in the returned list, even when patterns
overlap. It is zero when none match. This has no effect on checks, state, Inbox or alerts.

Each guarded file also has `guarded_kind`. It is `removed` when the file has deleted lines,
is binary, or its status is `deleted`, `renamed` or `type_changed`; otherwise it is
`added_only`. Removed or changed lines are what usually weakens a test, so the task sheet
marks them strongly. Added lines can also weaken a test (a new skip, an early return), which is
why additions-only files stay marked, with a lighter mark, and are never hidden.
`guarded_removed_count` counts the guarded files of kind `removed`; it is zero when none are.
The task sheet shows "N guarded files changed, M with removed lines" above Changes (only the
first part when M is 0). Hostd does not inspect added lines.

## Sessions (managed terminals)
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/sessions?active=1&with_task=1` | with `with_task=1` each session also has `task: {title, status, archived, repo_name}`, absent when the task is gone |
| GET | `/api/v1/sessions/{id}` | `alive`, `exists`, `attached_clients`, `attach_command` |
| GET | `/api/v1/sessions/{id}/output?lines=500&ansi=1` | live pane capture; once the session is gone (`live: false`), the final screen saved when hostd closed it (cancel/resume), else the raw output log with terminal control sequences stripped |
| POST | `/api/v1/sessions/{id}/input` | `{text, keys:["Enter","C-c","Up",…]}`; keys are whitelisted |
| POST | `/api/v1/sessions/{id}/resize` | `{cols, rows}`; `409` while a laptop/SSH tmux client is attached (that client owns the size). The window is left following the next attached client, never pinned |

## Events, notifications, approvals
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/events?since=SEQ&task_id=&session_id=&type=a,b` | ascending seq |
| GET | `/api/v1/notifications?unread=1&type=&severity=&task_id=&since=` | newest first, plus `unread` count. `detail` is the agent's last reply for waiting-for-input items (redacted, at most 4,000 characters); `""` for other and older items. Each item also carries its current state: `open` (still needs the user: a pending approval, the newest approval item of a task waiting for approval, or the newest question of an interactive task waiting for input), `outcome` (only on such an item once it no longer needs the user: `approved`, `rejected`, `expired`, `cancelled`, `answered`, `replied`, `task_completed`, `task_cancelled`, `task_failed`, or `closed` when the request or task is gone), `inbox_fit` (open approvals whose whole request fits the one-line quick Approve), `questions` (open agent questions only: Claude's `AskUserQuestion` questions `[{question, header, options:[{label, description}], multiSelect}]`, answered in place; absent when the request was stored cut) and `task` (`status`, `mode`, `repository_id`, `repo_path`, `working_dir`, `repo_name`; absent when the task is gone) |
| GET | `/api/v1/inbox?filter=all\|unread\|approvals\|problems&limit=200` | the Inbox ready to show: `{items, unread, latest_seq}`. hostd applies the rules: `agent.started` is left out; `unread` = not read (queried as such), `approvals` = open permission/approval items, `problems` = not `info` and no `outcome`; a task's older `agent.waiting_for_input` items fold into its newest one as `earlier: [{id, created_at, read_at}]` (no text: fetch it with `/notifications?task_id=&type=agent.waiting_for_input&limit=N`). Each item: `id, type, severity, task_id, session_id, approval_id, message, detail, created_at, read_at, open, outcome, inbox_fit, questions` (as in `/notifications`), `repo_name`, `task_status` (`""` when the task is gone), `card_actions: [{id, label}]` (the card's buttons in order: Approve/Reject only on an open structured approval that is not an agent question; Approve becomes `{open_task, "Review"}` when `inbox_fit` is false; Mark done only with the reply box) and `reply_allowed` (an open waiting-for-input item and `terminal.web_input_enabled`). `latest_seq` is read before the list: an event with a higher seq is not in it yet. Unknown `filter` → `400`. `message` and `detail` are redacted on the way out, here and in every notification response |
| POST | `/api/v1/notifications/{id}/read` · `/api/v1/notifications/read-all?task_id=` | read returns the item plus `unread` (the count after it); read-all returns `{marked, unread}`; with `task_id` only that task's items (the web app sends it when a task is opened). `agent.started` items are stored already read |
| GET | `/api/v1/approvals?status=pending&task_id=` | newest first. Each approval: `target` (command, path or URL, up to 8,000 bytes), `target_shown` (the same with hidden characters as markers like `⟨TAB⟩`, `⟨U+202E⟩`), `tool_input` (JSON, up to 8,000 bytes), `input_cut` (target was longer than 8,000 bytes and stored cut), `inbox_fit` (whole target fits a one-line Inbox quick approve: one line, ≤ 120 characters, nothing hidden, not cut), `risk_level` |
| POST | `/api/v1/approvals/{id}/approve` · `/reject` | body `{task_id, note?}`; task_id must match. Approve answers `409` when `input_cut` ("too long to review on the phone") and for an agent question (`action` `AskUserQuestion`: answer it instead); reject is allowed. `503` when the request cannot be read or the decision cannot be stored: nothing was stored or delivered, try again |
| POST | `/api/v1/approvals/{id}/answer` | agent questions only. Body `{task_id, answers: {"<question text>": "<answer>"}}`: exactly one non-empty answer (≤ 2,000 characters) per question, keyed by its exact text; an option label, labels joined with `", "` for multi-select, or the user's own text. Wrong or missing answers → `400`; cut input → `409`; expired → `410`; request unreadable or answer not stored → `503`. The request ends `answered` |

Approval `status`: `pending`, `approved`, `rejected`, `expired`, `cancelled`, or `answered`: an agent question
answered from the phone, or any request the user answered in the agent's own terminal prompt first
(the next `PostToolUse` of the same tool and target, or the hook going away while it waited).

## Web Push (phone alerts)
Every route needs a bearer token. The endpoint of a push subscription is a secret, so it travels
in the JSON body, never in the path or query, and the API never returns it. Only `GET /api/v1/push`
and the status and unsubscribe routes work while push is off; the others answer `409` with
`code: push_disabled`. The `409` bodies of the push routes carry a `code` field.

| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/push` | `{enabled: false}` when `notifications.web_push.enabled` is off. Otherwise `{enabled: true, public_key, key_hash}`: `public_key` is the VAPID public key (base64url) the browser subscribes with; `key_hash` identifies that key in stored subscriptions |
| POST | `/api/v1/push/status` | body `{endpoint}`. The caller's own row: `{subscribed: true, last_success_at, last_error}`, or `{subscribed: false}`. Works while push is off |
| POST | `/api/v1/push/subscriptions` | body below. `200 {subscribed: true}`. Creates or updates the caller's row for the endpoint; a token keeps at most 10 rows and the oldest is dropped. `409 code: push_disabled`; `409 code: key_changed` when `application_server_key` is not the current key (the app then asks the user to turn alerts on again); `400` for an invalid body |
| POST | `/api/v1/push/subscriptions/delete` | body `{endpoint}`. `200 {deleted}` (`true` when a row of the caller's was removed). Works while push is off. POST, because the endpoint is in the body |
| POST | `/api/v1/push/test` | body `{endpoint}`. Sends one sample alert to the caller's own row, without retries, and waits up to 15 s. `200 {ok, error}`: when `ok` is false, `error` is the push service's answer, e.g. `push service answered HTTP 403 BadJwtToken`. `404` when the endpoint is not the caller's subscription; `409 code: push_disabled` |

Subscribe body:
```json
{
  "endpoint": "https://web.push.apple.com/…",
  "keys": {"p256dh": "<base64url, 65-byte uncompressed P-256 point>", "auth": "<base64url, 16 bytes>"},
  "application_server_key": "<public_key from GET /api/v1/push>"
}
```

- `endpoint`: `https://` on port 443 with a known push host (see [security](security.md#endpoints)),
  at most 2,048 characters. The host is lowercased and the default port dropped, so one device is one row.
- `keys.p256dh` and `keys.auth`: base64url with or without padding.
- Status, unsubscribe and test read only `endpoint`. Subscribe and test apply the host allowlist;
  status and unsubscribe do not, so an owner can always look up or remove its own row.
- Bodies are capped at 8 KB.

## Commands (Chat)
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/commands` | registry: name, description, permission, params, examples |
| POST | `/api/v1/commands/parse` | `{text}` → `{command, args, language, confidence}` |
| POST | `/api/v1/commands/execute` | `{command, args, language, input, confirm_token?}`; write commands first return `needs_confirmation` + `confirm_token` |
| GET | `/api/v1/commands/history` | |

## Other
`GET /api/v1/usage` (provider totals; costs never estimated) · `GET /api/v1/usage/agents` (see
[Agent cards](#agent-cards)) · `GET /api/v1/audit`.

### Agent cards
`GET /api/v1/usage/agents?period=today|7d|all` (default `today`; any other value → `400`) returns
what the Resources tab's agent cards draw, already summed:

```json
{
  "period": "today",
  "since": "2026-12-19T17:00:00Z",
  "agents": [
    {
      "provider": "claude", "version": "2.1.334", "running_tasks": 2, "limits": [],
      "totals": { "input_tokens": 1200, "output_tokens": 42000,
                  "cache_read_tokens": 900000, "cache_creation_tokens": 30000,
                  "cache_hit_percent": 96.6 }
    },
    {
      "provider": "codex", "version": "0.177.3", "running_tasks": 0,
      "limits": [ { "window": "primary", "window_minutes": 300, "used_percent": 12,
                    "resets_at": "…", "observed_at": "…", "stale": false } ],
      "totals": { "output_tokens": 0, "…": "…" }
    }
  ]
}
```

- `agents`: one entry per provider whose CLI is installed (`GET /providers` `available`), in the
  same order; an installed agent with no usage has zero totals.
- `totals`: with `agents.usage_from_all_sessions` (default), every session the agent keeps on this
  Mac — Claude's transcripts under `~/.claude/projects` (subagents included), Codex's rollouts
  under `$CODEX_HOME/sessions` — terminal, IDE and hostd's tasks alike, read every minute and
  split by the host-local day each message (Claude) or token-count step (Codex) was spent.
  Sessions the agent already deleted (Claude Code's `cleanupPeriodDays`) no longer count. Off,
  or for an agent without session files (the mock), hostd's task rows: a session then counts
  fully in the period of its last update.
- `since`: host-local midnight for `today`, the midnight six days before today for `7d` (today and
  the six days before), absent for `all`.
- `input_tokens` is uncached input for every agent (Codex's own figure includes cached input;
  hostd subtracts it). `cache_hit_percent`: cache reads over all input (uncached, cache reads and
  cache writes), one decimal; `null` without input.
- `limits`: the newest plan-limit reading of each window, whatever the period, shortest window
  first. Window names are the agent's own (Codex: `primary`, `secondary`). `stale`: `resets_at`
  has passed, so `used_percent` no longer holds. An agent that never reported limits has `[]`.
  Readings come from hostd's tasks and, every minute, from the agents' own files on the Mac
  (Claude Code's cached usage, the newest Codex rollout), whichever is newer; `observed_at` is
  when the agent took the reading, so an old cache shows as old.
- Numbers are only what the agents reported: nothing is estimated.

`GET /api/v1/tasks/{id}` `usage` holds one row per session and model (`model`, `""` when the
source named none); a session's rows are rewritten on each reading, so row `id`s are not stable.
An interactive Claude session's rows include the subagents it started; a subagent on another
model adds that model's row.
A resumed session reads the same transcript (Claude) or rollout (Codex) as the session before
it, whose counts are cumulative, so its rows replace that session's rows: a task counts each
file once, under its latest session.
`GET /api/v1/usage` and `/host/resources` `usage` list providers in name order.

## Agent hooks (internal)
`POST /api/v1/hooks/{provider}/{event}?task_id=` — loopback peers only, header
`X-Hook-Token` must match the task. For `PermissionRequest` the call blocks until a
decision or expiry and returns `{decision: "allow"|"deny"|"", message, approval_id, updated_input?}`;
`updated_input` (the questions plus the answers) comes only with an answered agent question.

Events hostd registers: Claude Code: SessionStart, UserPromptSubmit, Notification, PermissionRequest,
PostToolUse, PostToolUseFailure, Stop, StopFailure, SessionEnd. Codex CLI: SessionStart, UserPromptSubmit, PostToolUse,
PermissionRequest, Stop, SessionEnd. `PostToolUseFailure` (Claude only) reports a Bash command that exited
non-zero or was interrupted. `StopFailure` (Claude only) ends a turn on an API error instead of `Stop`.

`StatusLine` (Claude only) is not a Claude hook: hostd's Claude tasks run `hostd statusline` as their
status line, which posts only `{"five_hour": {"used_percentage", "resets_at"}, "seven_day": {…}}`
(numbers, Unix seconds) from Claude Code's status line input and then prints the owner's own status
line (`agents.claude_statusline_command`). hostd keeps the windows as Claude's plan limits (shown by
`GET /usage/agents`), writing again only when the numbers change or a minute has passed. It is not
task activity: no last-activity touch, no task event, and the quiet-task alert is not reset.
Outside hostd's tasks (a terminal or IDE session whose own status line is `hostd statusline
--limits-file <data_dir>/claude-statusline-limits.json`) nothing is posted: the same numbers go to
that file (mode 0600, with the time the line saw them), which hostd reads every minute with
`~/.claude.json`.

Plan limits from any source publish `usage.updated` (no task, `source` the provider) only when a
window's percentage or reset time changed, so the phone redraws its agent cards; a newer
observation of the same numbers is stored without an event.

## WebSocket
`GET /api/v1/events/stream` (upgrade). JSON text frames:

```text
client → {"type":"auth","token":"pat_…","since":<last seq or 0>}   within 10 s
server → {"type":"hello","latest_seq":N,"client":"name#id","version":"…"}
server → {"type":"event","event":{seq,id,type,source,severity,task_id,session_id,session_seq,message,payload,created_at}}
server → {"type":"heartbeat","time":"…","latest_seq":N}            every 15 s (plus WS ping)
client → {"type":"ack","seq":N}                                     optional; stored per client
```

`version` (both streams' `hello`) names the build: the hostd version (as `/health` reports it), `+`,
and a short hash of the embedded web files, so it changes whenever the web app does. The web app
reloads itself when it changes while the page is open (redeploy or rollback; a hostd older than this
field sends none, which also counts as a change). While a reply, a question answer or any typed text
is unsent, or an input field is focused, it shows a "New version — tap to reload" banner instead.

Missed events (seq > since) are replayed first, then live events follow in order. Clients
drop anything with seq ≤ their cursor (duplicates) and persist the highest seq.

### Session stream
`GET /api/v1/sessions/{id}/stream` (upgrade) pushes a session's terminal instead of polling
`/output`. Same first-frame auth and origin check; permessage-deflate is negotiated.

```text
client → {"type":"auth","token":"pat_…","lines":1000,"ansi":true}   within 10 s; lines default 1000, max 10000
server → {"type":"hello","version":"…"}
server → {"type":"screen","from":N,"lines":[…],"live":true,"alive":true}
server → {"type":"heartbeat","time":"…"}                            every heartbeat interval (plus WS ping)
server → {"type":"error","error":"…"}                               then the stream closes
```

hostd looks at the terminal every 250 ms and sends a `screen` frame on connect and whenever it
changed. The terminal is a list of lines: keep your lines `[0, from)` and replace the rest with
`lines` (empty when the screen only got shorter). `live: false` means the tmux session is gone;
that frame carries its saved output and is the last one. `alive: false` means the agent process
exited. Typing and resizing stay on `POST /sessions/{id}/input` and `/resize`.

Event types: `task.created`, `task.status_changed`, `agent.started`, `agent.completed`,
`agent.failed`, `agent.waiting_for_input`, `agent.permission_requested`, `agent.stalled`, `agent.stop_failure`,
`approval.decided`, `session.disconnected`, `host.threshold_exceeded`, `tool.completed`,
`usage.updated`, `check.recorded` (`merge_request.updated` is reserved for the optional GitLab integration).

`agent.waiting_for_input` payload: `last_message` is the agent's last reply (redacted, at most
4,000 characters; `last_message_truncated: true` when cut). The key is absent when the agent
sent no text.

`agent.stalled` (warning) means an interactive RUNNING task has had no hook for
`agents.stall_alert_minutes` and its visible screen was the same at two captures one poll apart.
Payload: `quiet_minutes`. It creates an Inbox item "No activity for N min" with Open terminal and
is alerted like `agent.waiting_for_input`; it does not change the task's state. It is published
once per quiet spell: a new hook or a changed screen arms it again. No screen text is carried.

`agent.stop_failure` (info) records Claude's `StopFailure` hook: the turn ended on an API error
(`error`: `rate_limit`, `authentication_failed`, `billing_error`, `server_error`, …). Payload: `keys`
(the hook's field names) and `raw` (the hook payload without paths, redacted, at most 4,000
characters). It creates no Inbox item and no alert and does not change the task's state: no `Stop`
follows, so the task stays RUNNING and the quiet alert still fires.

`check.recorded` (info) is published once for each stored check run. Payload: `kind`, `check`, `result`,
`session_id`, `source` (`agent` or `hostd`). It creates no Inbox item and no alert.

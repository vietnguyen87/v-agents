# REST and WebSocket API (v1)

Base: `http(s)://HOST:PORT`. Every `/api/v1` route except hooks and the stream needs
`Authorization: Bearer pat_…`. Errors are `{"error": "..."}` with these codes:
400 invalid input · 401 auth · 403 disabled by config · 404 not found · 409 conflict/state/duplicate ·
410 expired · 412 bad confirmation · 422 invalid command parameters · 429 locked out ·
501 unsupported by provider.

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
| GET | `/api/v1/providers` | capabilities + availability for claude, codex (and mock if enabled) |
| GET | `/api/v1/providers/{id}/capabilities` | |
| GET | `/api/v1/repositories` | plus `allowed_roots` |
| POST | `/api/v1/repositories` | `{path, name?}` — must be a git repo inside an allowed root |

## Tasks
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/tasks?active=1&archived=1&status=` | |
| POST | `/api/v1/tasks` | `{title, description, provider, category, mode: interactive|headless, repository_id | working_dir, isolation: auto|worktree|none, start}` |
| GET | `/api/v1/tasks/{id}` | task, live session, approvals, notifications, usage, events. The task's `base_commit` is the start of its diff: the working-tree HEAD at first launch (empty tree when the repo has no commits); resume keeps it; empty for tasks recorded before it existed |
| GET | `/api/v1/tasks/{id}/diff` | what the task changed since its base: `{base, base_source: task_start|branch_start|head, isolated, files[{path, old_path, status, additions, deletions, binary, truncated}], truncated, note}`. Covers commits after base, uncommitted tracked changes and non-ignored untracked files; max 500 files. `status`: added, modified, deleted, renamed, copied, type_changed, untracked. `base_source` `branch_start` and `head` are the fallbacks for older tasks (see note). `410` working dir gone, `409` not a git repo |
| GET | `/api/v1/tasks/{id}/diff?path=P` | `{path, patch, binary, truncated}` for one changed file; `404` when P is not in the file list (including non-local paths). Patch is redacted and cut at 256 KB on a line boundary; binary files have no patch |
| POST | `/api/v1/tasks/{id}/start` | CREATED → RUNNING (or QUEUED when slots are full) |
| POST | `/api/v1/tasks/{id}/cancel` | Ctrl+C, then the session is closed after 3 s |
| POST | `/api/v1/tasks/{id}/complete` | "Mark done": WAITING_FOR_INPUT → COMPLETED (`marked done by user`), session closed as on cancel; other states `409` |
| POST | `/api/v1/tasks/{id}/reply` | body `{text}`. Types the text plus Enter into the task's session. Only for an interactive task in WAITING_FOR_INPUT, else `409` with `{error, status}`. `text` is 1–2,000 characters after trimming (`400` otherwise); control characters (newlines, Tab, Esc) become spaces, so it is one line. `403` when `terminal.web_input_enabled` is off. `200 {sent: true}`. Marks the task's unread `agent.waiting_for_input` notifications read. Audited as `task.reply` with the length only |
| POST | `/api/v1/tasks/{id}/resume` | finished task → new terminal session. With a `provider_session_id` the conversation is resumed; without one (the agent never started a conversation) the task is started again with its original prompt. `provider_session_id` is only set once the agent's first hook (or headless log) confirms the session |
| POST | `/api/v1/tasks/{id}/archive` | finished tasks only |

## Sessions (managed terminals)
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/sessions?active=1` | |
| GET | `/api/v1/sessions/{id}` | `alive`, `exists`, `attached_clients`, `attach_command` |
| GET | `/api/v1/sessions/{id}/output?lines=500&ansi=1` | live pane capture; once the session is gone (`live: false`), the final screen saved when hostd closed it (cancel/resume), else the raw output log with terminal control sequences stripped |
| POST | `/api/v1/sessions/{id}/input` | `{text, keys:["Enter","C-c","Up",…]}`; keys are whitelisted |
| POST | `/api/v1/sessions/{id}/resize` | `{cols, rows}`; `409` while a laptop/SSH tmux client is attached (that client owns the size). The window is left following the next attached client, never pinned |

## Events, notifications, approvals
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/events?since=SEQ&task_id=&session_id=&type=a,b` | ascending seq |
| GET | `/api/v1/notifications?unread=1&type=&severity=&task_id=&since=` | newest first, plus `unread` count. `detail` is the agent's last reply for waiting-for-input items (redacted, at most 4,000 characters); `""` for other and older items |
| POST | `/api/v1/notifications/{id}/read` · `/api/v1/notifications/read-all` | |
| GET | `/api/v1/approvals?status=pending&task_id=` | |
| POST | `/api/v1/approvals/{id}/approve` · `/reject` | body `{task_id, note?}`; task_id must match |

## Commands (Chat)
| Method | Path | Notes |
|---|---|---|
| GET | `/api/v1/commands` | registry: name, description, permission, params, examples |
| POST | `/api/v1/commands/parse` | `{text}` → `{command, args, language, confidence}` |
| POST | `/api/v1/commands/execute` | `{command, args, language, input, confirm_token?}`; write commands first return `needs_confirmation` + `confirm_token` |
| GET | `/api/v1/commands/history` | |

## Other
`GET /api/v1/usage` (provider totals; costs never estimated) · `GET /api/v1/audit`.

## Agent hooks (internal)
`POST /api/v1/hooks/{provider}/{event}?task_id=` — loopback peers only, header
`X-Hook-Token` must match the task. For `PermissionRequest` the call blocks until a
decision or expiry and returns `{decision: "allow"|"deny"|"", message, approval_id}`.

## WebSocket
`GET /api/v1/events/stream` (upgrade). JSON text frames:

```text
client → {"type":"auth","token":"pat_…","since":<last seq or 0>}   within 10 s
server → {"type":"hello","latest_seq":N,"client":"name#id"}
server → {"type":"event","event":{seq,id,type,source,severity,task_id,session_id,session_seq,message,payload,created_at}}
server → {"type":"heartbeat","time":"…","latest_seq":N}            every 15 s (plus WS ping)
client → {"type":"ack","seq":N}                                     optional; stored per client
```

Missed events (seq > since) are replayed first, then live events follow in order. Clients
drop anything with seq ≤ their cursor (duplicates) and persist the highest seq.

Event types: `task.created`, `task.status_changed`, `agent.started`, `agent.completed`,
`agent.failed`, `agent.waiting_for_input`, `agent.permission_requested`,
`approval.decided`, `session.disconnected`, `host.threshold_exceeded`, `tool.completed`,
`usage.updated` (`merge_request.updated` is reserved for the optional GitLab integration).

`agent.waiting_for_input` payload: `last_message` is the agent's last reply (redacted, at most
4,000 characters; `last_message_truncated: true` when cut). The key is absent when the agent
sent no text.

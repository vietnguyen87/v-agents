# Mechanics sheet — numbers that shape how the control center behaves

This is an application, not a game, so its "mechanics" are the timings, limits and
rules that decide how tasks, approvals, events and alerts behave. Each value says
where it comes from: **spec §N** (the written request), **code** (a fixed constant
in the source, file named), or **estimated** (my choice where the request gave no
number). There was no reference video to measure against.

## Network and access
| Value | Setting | Source |
|---|---|---|
| Default bind address | 127.0.0.1 | spec §6.1 |
| Default port | 8080 | spec §6.1 |
| Remote bind needs | `allow_remote: true` + TLS (or explicit insecure flag) | spec §15 |
| Refused binds | 0.0.0.0 / :: and public IPs | spec §15 ("prevent accidental public exposure") |
| Allowed private ranges | RFC1918, link-local, 100.64.0.0/10 (Tailscale) | spec §6.2–6.4 |
| Agent hook port (remote/TLS mode) | port + 1 on 127.0.0.1 | estimated |
| Client token | 256-bit random, `pat_` prefix, stored as SHA-256 | estimated (spec §15 "securely generated") |
| Failed auth lockout | 10 bad tokens → bad tokens refused 300 s, per client address; valid tokens always accepted | estimated |
| Client request timeout | 8 s (per profile, 2–60) | estimated |

## Tasks and sessions
| Value | Setting | Source |
|---|---|---|
| Task states | CREATED, QUEUED, RUNNING, WAITING_FOR_INPUT, WAITING_FOR_APPROVAL, COMPLETED, FAILED, CANCELLED | spec §9 |
| Max concurrent tasks | 4 (extra tasks wait as QUEUED, oldest first) | estimated |
| Session monitor interval | 2 s | code (`internal/task/manager.go`) |
| Quiet task alert (`agents.stall_alert_minutes`) | 5 min with no hook (counted from hostd's start at the earliest) and the same visible screen at two captures one poll apart → one Inbox item "No activity for N min" + alert; again only after a new hook, or a changed screen that then stays for 5 min; 0 = off, max 1440; RUNNING interactive tasks only, state unchanged | roadmap item A (5 min, Orca's heartbeat); estimated (re-arm rules) |
| Cancel grace before session is closed | Ctrl+C, then 3 s | estimated |
| Terminal size at start | 120 × 40 | estimated |
| Scrollback kept by tmux | 10 000 lines | estimated |
| Terminal view refresh | 1 s while the Terminal tab is open | estimated |
| Output lines fetched | 1 000 (terminal), 60 (task sheet) | estimated |
| Max text per input | 8 192 characters | estimated |
| Worktree isolation | default worktree (`workspace.default_isolation`, per-repo override); auto: new worktree when another active task uses the same repo | spec §7.1, user 2026-12-05 |
| Worktree start point | `origin/master`, fetched first (30 s cap, 10 s connect timeout); local ref + Inbox warning if the fetch fails | user 2026-12-05 |
| Task title / description limits | 200 / 20 000 characters | estimated |
| Acceptance criteria per task | at most 10, each 1–300 characters after trimming (control characters become spaces); fixed at creation | user 2026-12-20 |
| Verify run (`workspace.repositories.<name>.verify`) | timeout 600 s by default, 10–3600 s; one run per task; last 64 KB of output read, last 2,000 characters stored on fail or interrupt | user 2026-12-20 (timeout); estimated (output) |
| Categories | coding, code review, testing, debugging, research, design, documentation, operations | spec §7.1 |

## Approvals
| Value | Setting | Source |
|---|---|---|
| Approval window | 300 s, then the agent's own prompt stays in the terminal | estimated |
| Claude hook timeout | approval window + 15 s | code (`internal/agent/claude/claude.go`) |
| Risk levels | high (rm -rf, sudo, push, force, secrets…), medium (shell, file writes), low (rest) | estimated |
| Rejected responses | wrong task (409), duplicate (409), expired (410), agent no longer waiting (409) | spec §12 |

## Events, inbox and alerts
| Value | Setting | Source |
|---|---|---|
| Heartbeat | 15 s (WebSocket heartbeat + ping) | estimated |
| WebSocket auth deadline | 10 s for the first frame | estimated |
| Replay page size | 500 events | code (`internal/api/stream.go`) |
| Live buffer per client | 256 events, then the client catches up from the database | code (`internal/event/bus.go`) |
| Reconnect backoff | 1 s doubling to 30 s | estimated |
| Event retention | 30 days | estimated |
| Resource sample interval | 15 s | estimated |
| CPU / memory / disk alert thresholds | 90 % / 90 % / 90 % | estimated (configurable, spec §7.3) |
| Alert repeat cooldown | 600 s per metric | estimated |
| Critical severity | metric ≥ 98 % or high-risk approval | estimated |
| Metric history kept | 72 h | estimated |

## Chat commands
| Value | Setting | Source |
|---|---|---|
| Commands | usage, host_status, list_tasks, task_status, start_task, cancel_task, open_session, doctor | spec §7.4 |
| Commands needing confirmation | start_task, cancel_task | spec §7.4 ("external write actions") |
| Confirmation token lifetime | 120 s, single use, bound to command + arguments | estimated |
| Task id in chat | full id or first 8 characters | estimated |
| Languages | English, Vietnamese (accents optional) | spec §7.4 |

## Controls (Terminal tab)
| Control | Behaviour | Source |
|---|---|---|
| Ctrl | sticky: next typed letter is sent as Ctrl+letter | spec §7.2 |
| Esc, Tab, ↑ ↓ ← →, Enter, Ctrl+C, Ctrl+B | sent as named keys | spec §7.2 |
| Send | types the line, then Enter | estimated |
| Copy / Paste / Fit size / SSH attach | buttons under the terminal | spec §7.2 |

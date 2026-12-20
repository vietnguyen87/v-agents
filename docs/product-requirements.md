# Product requirements and status

## Study: evidence and confidence
No reference video or screenshots were supplied with the project, so nothing was observed
directly. Everything below comes from the written specification (V2).

| Capability (spec §3) | Source | Confidence |
|---|---|---|
| Five mobile tabs: Work, Terminal, Resources, Chat, Inbox | stated in spec as observed | high (as stated) |
| Workspace for agent tasks and sessions ("X Workspace") | stated | high |
| Central notification inbox ("Xnotify") | stated | high |
| Natural-language command assistant ("Thufir") | stated | high |
| Remote SSH terminal, multiple Claude Code/Codex sessions | stated | high |
| Exact screen layouts, colours, wording, gestures of the reference | not available | unknown — designed fresh |
| How the reference detects agent state, approvals, usage | not available | inferred: provider hooks/JSON |

Branding and names from the reference (X Workspace, Xnotify, Thufir) are not used.

## Key decisions
1. **Mobile client:** Flutter SDK unavailable on the build host → phone-first web client
   served by hostd, using only the public API. Flutter remains a follow-up.
2. **Terminal:** browsers cannot speak SSH. The Terminal tab drives managed tmux sessions
   (output, typing, special keys, resize) through the authenticated API; full SSH is done with
   any native SSH app using the shown attach command and host fingerprints.
3. **Agent state:** Claude Code and Codex CLI hooks (official interfaces) instead of screen scraping.
   Narrow exceptions, which only raise alerts: startup screens before the first hook, and the
   quiet task alert, which compares the visible screen between two polls (never its text) and
   leaves the task's state to hooks.
4. **Approvals:** Claude's PermissionRequest hook (Codex's too, interactive sessions only); fallback is the agent's own terminal prompt.
5. **Chat:** deterministic keyword/regex intent recognition for EN/VI (accent-insensitive)
   mapped to a registered command set; no LLM, no shell.
6. **One binary:** `hostd` also provides the in-pane launcher and hook forwarder, so the spec's
   separate `agentctl` CLI was folded into `hostd` subcommands (token, backup, restore).

## Acceptance criteria (spec §20)

Legend: ✅ demonstrated by automated test · 🟢 demonstrated with real Claude Code ·
🟡 implemented, not verified end-to-end here · ⛔ not done

### Local operation
| Criterion | Status |
|---|---|
| Start backend without cloud infrastructure | ✅ |
| Initialise SQLite automatically (WAL, migrations) | ✅ |
| Authenticate a client | ✅ |
| Retrieve host status through localhost | ✅ |

### Network connectivity
| Criterion | Status |
|---|---|
| Configure LAN / FortiClient / Tailscale connection profiles (labels, no VPN SDK) | 🟡 implemented in the web client |
| Connect through a reachable private network | 🟡 config validated by tests; not tested from a phone |
| Authenticated API and WebSocket connections | ✅ (localhost) |
| Verified SSH connection | 🟡 fingerprints + attach command provided; SSH itself is the user's SSH app |
| Report connectivity failures clearly | 🟡 connection test distinguishes timeout / network / auth / WebSocket |
| Real FortiClient connectivity | ⛔ must be tested in the authorised corporate environment |

### Agent execution
| Criterion | Status |
|---|---|
| Create a Claude Code task | 🟢 |
| Independent persistent terminal session | ✅ 🟢 |
| Two tasks concurrently | ✅ |
| Inspect status and output | ✅ 🟢 |
| Disconnect client without stopping tasks | ✅ (clients never affect task state; daemon restart also survived) |
| Reconnect to the correct sessions | ✅ |
| Recover task metadata after backend restart | ✅ |

### Events and approvals
| Criterion | Status |
|---|---|
| Receive agent events through WebSocket | ✅ |
| Persist important events | ✅ |
| Retrieve missed notifications after reconnection | ✅ |
| Handle a supported approval request | ✅ 🟢 |
| Reject unauthorised / duplicated approvals | ✅ |
| Open related terminal when structured approval is unsupported | ✅ (notification action "Open terminal"; expired requests) |

### Security
| Criterion | Status |
|---|---|
| Reject unauthenticated requests | ✅ |
| Reject invalid command parameters | ✅ |
| Verify SSH host identity | 🟡 fingerprints exposed for comparison; verification happens in the SSH app |
| Protect stored credentials | ✅ server stores hashes only · 🟡 browser keeps its token in local storage |
| Prevent accidental public exposure | ✅ |
| Preserve provider permissions | ✅ 🟢 permission mode untouched by default |

## Remaining gaps
Prioritised backlog with next steps: [project-roadmap.md](project-roadmap.md).

- Native Flutter app (secure OS keychain storage, built-in SSH terminal).
- Optional GitLab commands (pending_merge_requests, check_mr, review_mr, approve_mr, merge_mr)
  and the `merge_request.updated` event source.
- Bubble Tea desktop TUI (optional in spec).
- Task progress percentage: no provider reports it, so it shows "not reported".
- Interactive-session cost: Claude reports cost only for headless runs. Codex reports no usage
  or cost for interactive sessions, and tokens only (no cost) for headless runs.

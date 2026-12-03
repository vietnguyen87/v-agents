# Testing

## Automated (deterministic, no AI provider)
```bash
GOTOOLCHAIN=local go test ./...
```
| Suite | Covers |
|---|---|
| `internal/config` | localhost default, refusal of 0.0.0.0/public binds, TLS requirement |
| `internal/security` | token hash-only storage, rotate/revoke, lockout, redaction, path guard incl. symlink escape |
| `internal/approval` | delivery once, mismatch/duplicate/expired/orphaned refusals, risk levels |
| `internal/command` | EN/VI intent table, parameter validation (injection), confirmation binding and single use |
| `internal/event` | global/per-session ordering, replay after cursor, lagged subscribers |
| `internal/storage/sqlite` | idempotent migrations, WAL, backup/restore |
| `internal/agent/claude` | hook registration, permission mode untouched, resume/headless argv, usage parsing, hook output format |
| `internal/agent/codex` | per-event `-c hooks.<Event>` overrides and TOML quoting, launch argv order |
| `internal/session` | resize with/without attached clients, raw-log cleaning (all escape forms, cursor-positioned text), captured screen survives cleaning |
| `internal/task` | lifecycle transition table; diff base resolution (recorded base, branch-start and HEAD fallbacks, missing base); launch copies `.worktreeinclude` files and keeps the worktree on failure; copy warnings are capped and redacted |
| `internal/api` | archive body and 409 with preview; worktree preview and removal endpoints |
| `internal/workspace` | task diff on temp repos: commits, uncommitted and untracked files, filter drivers not run, literal pathspecs, symlinks not followed, unchanged paths refused, branch-start reflog; `.worktreeinclude` copy (ignored literal paths only, no overwrite, cap copies nothing, linked list refused); worktree removal (clean branch deleted, blockers, reset-away commits, ignored-file losses, location, prune and restore) |
| `tests` (E2E) | builds `hostd`, runs `--self-test` and `--screenshot` against real tmux + git with the mock agent |

### The self-test (`hostd --self-test report.json`)
Runs a sandbox (temp data dir, private tmux server, temp git repo, mock agent) and drives it
over HTTP/WebSocket:
1. **auth** — no token / wrong token → 401, valid → 200
2. **move** — task CREATED → RUNNING → WAITING_FOR_APPROVAL in a live tmux session
3. **act** — approve → agent receives it and exits 0 → COMPLETED; mismatched and duplicate approvals → 409
4. **commands** — Vietnamese and English parsing, invalid parameter → 422, write command asks for confirmation, forged confirmation → 412
5. **events** — WebSocket replay from 0 is ordered; reconnect from the cursor gets only new events; notifications persisted
6. **startup_prompt** — a startup screen with no hook → WAITING_FOR_APPROVAL + Inbox item (Open terminal only); Enter clears it → RUNNING → COMPLETED
7. **restart_and_done** — no provider session id before the first hook; resume after a cancel at the startup screen starts a new session; WAITING_FOR_INPUT → Mark done → COMPLETED, again → 409
8. **reply** — the Inbox item of a task waiting for input carries the agent's last reply; a quick reply reaches the agent; a reply once the task moved on is refused
9. **diff** — a task records `base_commit` at launch; the diff lists a modified tracked file and a new untracked file, marks the task not isolated with a note; a file patch is redacted; an unlisted path → 404
10. **worktree_lifecycle** — the sandbox repo ignores `.env` and `plans/` through `core.excludesFile`, and `.worktreeinclude` lists `.env`. A worktree task gets `.env`; a clean archive removes the worktree and its empty branch; a task that writes `plans/r.md` keeps its worktree on archive, with a `worktree.warning` Inbox item naming `plans/`; a stale `loss_hash` → 409; the confirmed hash → removed; resume recreates the worktree at the same path with `.env`; an untracked file is a blocker: removal → 409, archive keeps it
11. **concurrency_recovery** — two tasks at once (second isolated in a worktree); daemon restart re-attaches both live sessions; a killed session becomes FAILED; cancel works
12. **hud** — host status/resources served; Work tab rendered

The mock agent (`internal/agent/mock`) is a real process using the same hook protocol as
Claude Code, but it never contacts an AI service. Its `write_files` scenario writes the files
named in `files:a,b` (relative to its working directory, never outside it), then waits like
`idle`. Passing these steps proves the harness, not a provider.

## Real Claude Code (opt-in, uses your Claude account)
```bash
GOTOOLCHAIN=local go test -tags realagent -run RealClaude -v ./tests/
```
Starts Claude Code in a sandbox with `claude_permission_mode: manual`, accepts the
workspace-trust prompt through the terminal API (↓, Enter), waits for the structured
approval of `touch hook-check.txt`, approves it via the API and checks the file appears; then
checks the Stop hook moves the task to WAITING_FOR_INPUT; then runs a headless task and checks
provider-reported usage and cost are stored.

Last run on the build host (Claude Code 2.1.332): **passed** — approval `Bash "touch
hook-check.txt"` (risk medium) delivered and executed; task reached WAITING_FOR_INPUT with a
provider session id; headless usage recorded with cost from the stream-json result.

## Real Codex CLI (opt-in, uses your Codex login)
```bash
GOTOOLCHAIN=local go test -tags realagent -run RealCodex -v ./tests/
```
Starts an interactive Codex task in a sandbox with `agents.codex_approval_policy: on-request`,
answers Codex's folder-trust and "Hooks need review"
prompts through the terminal API, and checks in order: an escalated `touch hook-check.txt`
surfaces as a structured approval (WAITING_FOR_APPROVAL) and runs after approval; the Stop hook
moves the task to WAITING_FOR_INPUT with a Codex session id; a new terminal prompt moves it back
to RUNNING and ends again. Then a headless `codex exec` task completes and provider-reported
token usage is stored. Costs a few cents. Verified with codex-cli 0.172.0.

Also run on 2026-12-02 against the user's own hostd (not a sandbox), through the public API with
the real Teams webhook and untrusted hooks in a new folder: both startup screens ("Trust this
folder?", "Hooks need review") were announced as WAITING_FOR_APPROVAL with an Inbox item and
alert before being answered; the approval, "Waiting for your input" and next-prompt steps
passed as above, and no webhook delivery was dropped.

Side effect: the test build's hook trust is stored in `~/.codex/config.toml`, so the next Codex
task started by your own hostd asks for "Hooks need review" once more.

## Not verified here
- Worktree lifecycle on a real repository (a real Claude task on `be-paylater` with that repository's
  own `.worktreeinclude`): pending, it needs the user's file. The self-test and unit tests use
  sandbox repositories only. See the [roadmap](project-roadmap.md).
- FortiClient VPN, LAN-from-phone and Tailscale connectivity: configuration paths are
  implemented and documented; real connectivity must be tested in your environment.
- The web client was syntax-checked and its API calls are the ones exercised by the E2E
  suite, but it has not been driven in a real phone browser by an automated test.
- Native SSH client flows (key auth, fingerprint prompt) are those of your SSH app; hostd only
  reports the fingerprints and the attach command.

## Manual end-to-end checklist
1. Start hostd, open the web app, paste the bootstrap token → connection dot turns green.
2. Register a repo, create two Claude tasks on it → second gets a worktree.
3. Terminal tab: answer the trust prompt (↓, Enter), watch output, try Ctrl+C on a scratch task.
4. Close the browser tab, wait, reopen → tasks still running, Inbox shows missed events.
5. Stop and restart hostd → tasks keep running and are shown as live.
6. Trigger a permission prompt (e.g. `claude_permission_mode: manual`) → Inbox Approve works;
   approving the same request again is refused.
7. Chat: "danh sách task", "tình trạng máy chủ", "hủy task <id>" → asks to confirm.

# Testing

## Automated (deterministic, no AI provider)
```bash
scripts/gate.sh fast   # go vet + go test -short ./... (end-to-end tests skip), ~10–20 s
scripts/gate.sh full   # fast + go test ./tests/... + the browser suite, ~70 s
```
CI (`.github/workflows/gate.yml`, `ubuntu-latest`) runs `full` on every pull request and every push to `main`, and
uploads the Playwright report and traces when it fails. Plain `GOTOOLCHAIN=local go test ./...`
still runs every Go suite.
| Suite | Covers |
|---|---|
| `internal/archtest` | dependency rule: no core package imports `gorm`, `database/sql`, `gin`, `gorilla/websocket`, `os/exec`, `net/http`, `gopsutil` or an adapter package; `internal/domain` imports only the standard library; the allowlist is empty and a stale entry fails |
| `internal/domain` | task status transition table; start point validation (`ref_test.go`: empty, too long, leading `-`, spaces and control characters refused) |
| `internal/config` | `AllowedHosts`; localhost default, refusal of 0.0.0.0/public binds, TLS requirement; `web_push` needs a subject (or `app_url`), https or mailto only; repository `verify` (`verify_test.go`): timeout default 600, 10–3600, command one line of 1–200 characters; `agents.claude_statusline_command` empty by default, one line of at most 500 characters; `agents.plan_limit_refresh_minutes` 5 by default, 0 or 2–1440; `agents.usage_from_all_sessions` on by default |
| `internal/security` | token hash-only storage, rotate/revoke, lockout never refuses a valid token and audits only the first failure and the lockout, failure window restarts, redaction, path guard incl. symlink escape |
| `internal/approval` | delivery once, mismatch/duplicate/expired/orphaned refusals, risk levels incl. unreadable commands (lines, length, hidden characters, space runs), hidden-character markers, target kept whole and `inbox_fit`, cut input cannot be approved but can be rejected |
| `internal/command` | EN/VI intent table, parameter validation (injection), confirmation binding and single use |
| `internal/event` | global/per-session ordering, replay after cursor, lagged subscribers |
| `internal/notification` | Web Push (no network, fake push services): RFC 8291 test vector and size limits; VAPID JWT verifies and is reused for an hour; fan-out where one stuck device does not delay the others (15 s deadline); result classes (404/410/`VapidPkHashMismatch` delete, 429/5xx/network retry, `Retry-After`, other 4xx kept as last error); no redirects, endpoint never in an error; endpoint allowlist; Teams only when no phone accepted the alert; excerpt only when enabled and cut to fit; subscription store: prune of revoked tokens and other keys, 10-per-token cap, endpoint takeover, test sends once, VAPID key created once |
| `internal/check` | built-in command list; `pass`/`fail` only for a clean last statement (no pipe, background, loop or condition; `cd` and env assignments only before it); env values never kept; secret-named arguments masked; 200-character cap |
| `internal/storage/sqlite` | idempotent migrations, WAL, backup/restore; migration `0005` upgrades an existing database and cascades on token delete; migration `0009` gives existing tasks an empty model and effort; migration `0010` gives them no acceptance criteria, which round-trip as a JSON array (`task_acceptance_criteria_test.go`); repository round trips; one client ack cursor per client (`ack_repo_test.go`); migration `0011` gives existing check runs the source `agent` (`check_run_source_test.go`); usage (`usage_repo_test.go`): migration `0012` keeps old rows with no model and allows one row per session and model, a session's rows replaced together keeping `created_at`, a resumed session replacing the rows of the session that read the same file (not headless rows or other tasks), migration `0013` naming Claude transcript rows and keeping only the newest session per file, `updated_at` filter in any zone, rows without a model listed with their provider session id, running/waiting counts per provider; plan limits (`limit_repo_test.go`): newest reading per window (a lower percentage of the same window or a reading of an earlier window is not kept), `Save` reports a move only for a new window or a changed percentage or reset time, other windows kept, shortest first, survives reopening, a broken value skipped |
| `internal/usage` | one row per model and one costed row (a cost is never split), limits saved per provider, providers in name order; model backfill only where the transcript names a model and its totals equal the stored row, keeping its times (`tracker_test.go`); a reading reported on its own is skipped when unchanged within a minute, and `OnLimitsChanged` runs once per new percentage or reset time, not for a re-observed reading or limits that came with task usage; fetched limits kept per fetcher, one fetcher's error reported without stopping the others; agent cards (`cards_test.go`): period parsing, `today` from midnight in Asia/Saigon at 00:30 and `7d` from the midnight six days before, one card per installed agent in order, task rows for an agent never scanned, zero card for an agent without rows, cache hit %, stale limit after its reset, JSON field names (no `by_model`, `top_tasks` or task count); session scan (`sessions_test.go`): a scanned agent sums its session files by day whatever the task rows say (today, 7d, all), a rescan reads only changed files, forgets vanished ones and keeps a failed file's last reading while reporting it; limits reported on their own (status line) written again only when the numbers change or after a minute (`tracker_test.go`); limits read from the agents' files kept per provider, a provider without them skipped, one reader's error reported without stopping the others (`tracker_test.go`) |
| `internal/gitexec` | output cap (given limit cuts and reports, default cap fails), exit status carried by the error, timeout stops git, derived runners never change their parent, mutating runner sets `core.hooksPath` and the longer timeout, configured filter drivers blanked |
| `internal/checkexec` | real processes (`checkexec_test.go`): exit status (128+n for a signal), the output keeps its end, a timeout, hostd stopping and a normal exit each kill a background child in the process group, a command that exits before the timeout keeps its exit code even when a background child holds its output past it, the environment holds only the allowlist (an agent hook token, a client token and other variables set in the test stay out), a leftover group is killed only when its leader has the recorded start time |
| `internal/agent` | Bash hook payloads (`bashrun_test.go`): `PostToolUse` exit 0, `PostToolUseFailure` `Exit code N` and interrupts; denied, blocked, timed-out and background calls not recorded; session files (`session_usage_test.go`): lines read across the buffer without their newline, an overlong line skipped whole, empty lines not passed; matching regular files listed with their size, symlinks and a missing root none |
| `internal/agent/claude` | hook registration (incl. `PostToolUseFailure` and `StopFailure`), permission mode untouched, resume/headless argv, `--model`/`--effort` (golden argv, new and resume, a value with a quote and a semicolon), usage parsing (transcript split by model, streamed messages counted once, `<synthetic>` left out; subagent transcripts summed into the session, workflow agents included, a message shared with the session counted once, files outside `~/.claude` or unreadable left out, other folders of the session not read), transcript found by session id (unsafe ids refused), hook output format; the task settings name hostd's status line command, none without one; session days (`session_days_test.go`): every transcript under `~/.claude/projects` listed (subagents included), each message counted once by the local day of its timestamp, Claude Code's notices, user lines and overlong lines left out, paths outside `~/.claude` refused; plan limits from Claude Code's usage cache in `~/.claude.json` (five-hour and weekly windows under the status line's names, observed at `fetchedAtMs`), none for another account, a missing file or an unknown shape (`usage_cache_test.go`); the status line file is read with the cache, both readings returned, the cache alone without the file; `/usage` refresh (`usage_fetch_test.go`, fake `claude`): runs in the probe directory with the no-session, restricted, strict-MCP arguments and returns the rewritten cache, a result with a model turn stops all later runs, an error or unknown result fails that run only, no probe directory or executable fetches nothing |
| `internal/agent/codex` | per-event `-c hooks.<Event>` overrides and TOML quoting, launch argv order (golden argv), `-m` and `-c model_reasoning_effort` in every launch form (golden argv; a value with a quote and a semicolon stays one argument and parses back as TOML); rollout read: `CommandExecution` runs, offsets, oversized lines, unsafe paths refused; rollout usage (`usage_test.go`): last `token_count` wins, uncached input (floored at 0), model from the last `turn_context`, limits from the last non-null `rate_limits` at its timestamp, a null window is no reading; headless input counted the same way; plan limits from the newest rollout by write time across day folders, none when it has no limits or there are no sessions; session days (`session_days_test.go`): cumulative `token_count` totals split by the local day of each step across midnight, uncached input, a repeated or restarted total adds nothing, rollouts listed, paths outside the sessions directory refused; app-server limits (`limits_fetch_test.go`): handshake then `account/rateLimits/read`, notifications skipped, an error reply or no answer is an error, both windows under the rollout's names observed now, incomplete or unknown shapes no reading, a fake `codex app-server` script end to end, a missing executable no reading |
| `internal/agent/hookclient` | status line (`statusline_test.go`): only `five_hour` and `seven_day` numbers are posted (no path, model, cost or spend), null or incomplete windows are no reading; the owner's command gets the same input and its output is the line; no command prints nothing, no reading posts nothing, outside a task only the owner's line runs; outside a task with `--limits-file` the two windows go to that file (`limits_file_test.go`: mode 0600, numbers only, read back observed at the write time, no temporary file left; nothing written in a task, for a null reading, or when the file cannot be written), and a missing, oversized, non-regular or unknown file is no reading; a slow or missing daemon does not hold the line past 500 ms, a hanging command is killed at its timeout with nothing printed |
| `internal/session` | resize with/without attached clients, raw-log cleaning (all escape forms, cursor-positioned text), captured screen survives cleaning |
| `internal/task` | lifecycle transition table; diff base resolution (recorded base, branch-start and HEAD fallbacks, missing base); launch copies `.worktreeinclude` files and keeps the worktree on failure; copy warnings are capped and redacted; start point (`startpoint_test.go`): fresh default fetch, fetch failure → local ref with `base_fetch`, missing default → HEAD with `base_ref_missing`, chosen ref used, isolation defaults, `branch_from` requires worktree; check recording (`checks_test.go`): Claude and Codex runs, `PostToolUseFailure` status, recording rules, newest per check with `stale`; model and effort (`model_effort_test.go`): validation, provider lists, values carried to launch and resume; acceptance criteria (`acceptance_criteria_test.go`): count and length limits, control characters to spaces, trimming, in the prompt of the first launch and a restart, no prompt on resume; verify runs (`verify_test.go`, fake `CheckRunner`): pass, fail and timeout stored with source `hostd`, head and fingerprint from the start and a redacted tail; refused while an agent turn may run, without a configured command or a registered repository, without a live work tree, and for a second request; hostd and agent runs of the same command listed apart; a run in progress when hostd stops stored as interrupted before `Run` returns; a run left by a hostd that did not stop killed through `KillLeftover` and stored as interrupted at the next start; the task sheet's verify button (`verify_action_test.go`): offered in the states and with the command, repository and work tree `Verify` needs, disabled "Check running…" while a run is in progress, gone once hostd stops; `StopFailure` (`stop_hook_test.go`): recorded as `agent.stop_failure` with its keys and a redacted payload without paths, task left RUNNING, no other event; status line (`status_line_test.go`): Claude launches get `hostd statusline` with `--run` for the configured owner command; a `StatusLine` event stores five_hour and seven_day as Claude's limits observed now, does not move last activity, writes no event and leaves the quiet alert on time; a bad token is refused and missing or incomplete windows are no reading |
| `internal/api` | Host allow-list (421 on every kind of route and the WebSocket upgrade); valid token works after the lockout (HTTP and WebSocket), bounded audit rows; approve of a cut request → 409, list fields; archive body and 409 with preview; worktree preview and removal endpoints; push routes: body validation (allowlist, P-256 point, 16-byte auth, `key_changed`), `push_disabled`, status/delete/test only for the caller's own rows, endpoint canonicalised; `/sw.js` served from the root with `no-cache`; repositories report `isolation` and the defaults, `branch_from` validation (`startpoint_test.go`); `GET /tasks/{id}/checks` (`checks_test.go`); providers list `model`/`efforts`, create with model and effort, `400` for an unlisted effort or a malformed value (`model_effort_test.go`); `acceptance_criteria` cleaned and returned, `[]` when absent, `400` for too many, empty, too long or non-string values (`acceptance_criteria_test.go`); `/host/ssh` with a fake `HostInfo` (`host_ssh_test.go`); `GET /usage/agents` lists installed agents only, in registry order, `today` by default, `all` without `since`, `400` for another period (`usage_agents_test.go`). Rows are seeded through the SQLite repositories (`seed_test.go`); `POST /tasks/{id}/verify` with the real runner (`verify_test.go`): a body naming a command → 400, wrong state or no command → 409, second request → 409, result listed with `source`, audited with the client |
| `internal/app` | enabling Web Push alone builds the sender and the alert loop; the VAPID key survives a restart; a verify run left by an earlier hostd is settled only by a hostd that binds its port (`verify_recovery_test.go`) |
| `internal/workspace` | runs as `workspace_test` on the real `gitexec` runner, except the pure checks. Prompt (`workspace_test.go`): parts in order, numbered acceptance criteria after the description with one more hand-off line, and the prompt without criteria unchanged. Recording fake runner (`git_test.go`): worktree add, checkout and the start-point fetch use the mutating runner, the fetch with its timeout, blanked credential helper and askpass, no prompt and the allowed protocols; repository health checks run no configured `core.fsmonitor` (`health_test.go`); task diff on temp repos: commits, uncommitted and untracked files, filter drivers not run (smudge included, at worktree add and restore, also behind `includeIf` onbranch/gitdir), `submodule.recurse` not followed by worktree add, literal pathspecs, symlinks not followed, unchanged paths refused, branch-start reflog; `.worktreeinclude` copy (ignored literal paths only, no overwrite, cap copies nothing, linked list refused); worktree removal (clean branch deleted, blockers, reset-away commits, ignored-file losses, location, prune and restore); start point (`startpoint_test.go`): remote-branch split, fetch against a local bare remote (fails fast when unreachable, ignores the repository's ssh command), resolution, worktree from a given commit; check fingerprint (`fingerprint_test.go`): staged, unstaged and untracked content, no repository program run, links and FIFOs not followed |
| `tests` (E2E) | builds `hostd`, runs `--self-test` and `--screenshot` against real tmux + git with the mock agent; `--sandbox-serve` prints its JSON line, runs a task over the API and removes the sandbox on SIGTERM. Skipped under `-short` |
| `tests/browser` | Playwright, see [Browser](#browser-playwright) |

### The self-test (`hostd --self-test report.json`)
Runs a sandbox (temp data dir, private tmux server, temp git repo, mock agent) and drives it
over HTTP/WebSocket:
1. **auth** — no token / wrong token → 401, valid → 200
2. **move** — task CREATED → RUNNING → WAITING_FOR_APPROVAL in a live tmux session
3. **act** — approve → agent receives it and exits 0 → COMPLETED; mismatched and duplicate approvals → 409
4. **approval_review** — mock scenario `approve_long`: a ~550-byte command whose tail is pushed out of view by spaces is stored whole, risk high, `inbox_fit` false; then a 9,000-byte command is marked `input_cut`, approve → 409, reject is delivered → COMPLETED
5. **question** — mock scenario `question` (Claude-style `AskUserQuestion`, one single- and one multi-select question): plain approve → 409, an answer missing a question → 400, a full answer reaches the agent as its updated input (multi-select joined with `, `) → COMPLETED, request `answered`
6. **host_check** — `Host: rebind.evil.example` → 421 on `/health`; `localhost` and `127.0.0.1` → 200
7. **commands** — Vietnamese and English parsing, invalid parameter → 422, write command asks for confirmation, forged confirmation → 412
8. **events** — WebSocket replay from 0 is ordered; reconnect from the cursor gets only new events; notifications persisted
9. **startup_prompt** — a startup screen with no hook → WAITING_FOR_APPROVAL + Inbox item (Open terminal only); Enter clears it → RUNNING → COMPLETED
10. **restart_and_done** — no provider session id before the first hook; resume after a cancel at the startup screen starts a new session; WAITING_FOR_INPUT → Mark done → COMPLETED, again → 409
11. **reply** — the Inbox item of a task waiting for input carries the agent's last reply; a quick reply reaches the agent; a reply once the task moved on is refused
12. **diff** — a task records `base_commit` at launch; the diff lists a modified tracked file and a new untracked file, marks the task not isolated with a note; a file patch is redacted; an unlisted path → 404. The same step runs the mock `checks` scenario: `/checks` lists `go test ./...` as pass, `go build ./...` as fail with its output tail (exit 1), and `go vet ./... | tail -3` as unknown; no Inbox item is made for `check.recorded`
13. **worktree_lifecycle** — the sandbox repo ignores `.env` and `plans/` through `core.excludesFile`, and `.worktreeinclude` lists `.env`. A worktree task gets `.env`; a clean archive removes the worktree and its empty branch; a task that writes `plans/r.md` keeps its worktree on archive, with a `worktree.warning` Inbox item naming `plans/`; a stale `loss_hash` → 409; the confirmed hash → removed; resume recreates the worktree at the same path with `.env`; an untracked file is a blocker: removal → 409, archive keeps it
14. **start_point** — the sandbox repo has a bare `origin`; the main checkout sits on `feat/local` with a commit of its own while `origin/master` has moved on. A task with default settings gets a worktree that starts at the freshly fetched `origin/master`, its diff lacks the feature commit, and it has no warning; "Branch from" `feat/local` starts at the feature commit; `branch_from` starting with `-` → 400; with the remote URL made unreachable the task still starts from the local `origin/master` and gets one `worktree.warning` naming the fetch failure and that commit
15. **verify** — the sandbox repository is registered as `demo-service`, whose configured verify command fails printing a `FAIL` file when one exists. In a finished worktree task: a body naming a command → 400; a run → 202, a second request while it runs → 409; `/checks` lists a `pass` (exit 0, not stale) with source `hostd`; with a `FAIL` file holding a token the next run is a `fail` (exit 3) whose tail is redacted; the command a request named never ran; both runs are audited as `task.verify` with the client as actor
16. **concurrency_recovery** — two tasks at once (second isolated in a worktree); daemon restart re-attaches both live sessions; a killed session becomes FAILED; cancel works
17. **usage_cards** — `GET /usage/agents?period=7d` lists one card per agent `/providers` reports installed (mock always; Claude Code and Codex when the machine has them), in the same order, with a start time; `period=week` → 400
18. **lockout** — 13 bad tokens from the sandbox address → bad tokens get 429; the valid token still → 200 (runs last among the API steps)
19. **hud** — host status/resources served; a dashboard image drawn by hostd in Go (`internal/snapshot`, not the web app) is not blank

The sandbox repository has a bare `origin` (`initRepoWithOrigin`). Tasks made by the older steps
(`CreateTaskFor`) ask for isolation `auto` explicitly, so they do not depend on the new default
`worktree`; the worktree steps ask for `worktree` explicitly, and `start_point` relies on the default.

The self-test does not cover Web Push: no step subscribes a device or sends a push. Push is
covered by the unit tests above (no network) and by the manual checks below.

### The test sandbox server (`hostd --sandbox-serve`)
Starts the same sandbox as the self-test (mock agent by default, nothing seeded) and prints one JSON
line, `{"url":"http://127.0.0.1:<port>","token":"pat_…","repo":"<abs path>"}`, then serves until
SIGINT/SIGTERM/SIGHUP and removes the sandbox. The browser suite uses it; it is not for real use.
Claude Code and Codex are not disabled in it: a task created with that provider would run the
real agent with your login. The server listens on `127.0.0.1` only and needs the printed token. If the
process is killed with SIGKILL, remove the leftovers by hand: `tmux -L pa-selftest-<pid>-<n>
kill-server` (`tmux -L <name> ls` to find it; sockets are under `$TMUX_TMPDIR` or `/tmp/tmux-$UID`)
and the `hostd-sandbox-*` directory in `$TMPDIR`.

The mock agent (`internal/agent/mock`) is a real process using the same hook protocol as
Claude Code, but it never contacts an AI service. Its `write_files` scenario writes the files
named in `files:a,b` (relative to its working directory, never outside it), then waits like
`idle`. A headless mock run reports a fixed usage reading (`mock.MockUsage`: output on model
`mock-1`, a 5h window with 88% left and a weekly window past its reset), so the Resources cards
have something to draw; interactive mock runs report none. Passing these steps proves the
harness, not a provider.

## Browser (Playwright)
```bash
cd tests/browser && npm ci && npx playwright install webkit && npx playwright test
```
Drives the web app (`apps/mobile/web`) in WebKit with the iPhone 15 preset against
`hostd --sandbox-serve`, which Playwright builds and starts (`playwright.config.ts`) and stops
with SIGTERM. Each spec creates its own mock task through the API, looks only at that task and
cancels it if still open; nothing is seeded. Waits are on visible state, never fixed sleeps;
a trace and screenshot are kept only for a failed spec. About 6 s once `hostd` is built.

| Spec | Checks |
|---|---|
| `connect` | a `#token=` link connects (green dot), no profile sheet, the token leaves the URL; without a token the profile sheet opens |
| `host-down` | a 502 with no JSON body on the task list (a proxy answering for a stopped hostd) shows "hostd is not responding (HTTP 502 from the proxy in front of it)"; hostd's own 503 with an `{error}` keeps that text; when the event stream drops and `/health` answers 502 the top bar reads "hostd not responding". Checked against `main`'s `app.js` (2026-12-20): the first and last fail there |
| `approve` | the Inbox item shows the whole command; Approve → COMPLETED; the item then reads Approved with a grey bar and leaves the Approvals filter; opening the task marks all its items read |
| `question` | an agent question shows option buttons (single-select replaces, multi-select keeps both); Send stays off until both are answered; the agent receives the answers → COMPLETED |
| `reply` | a waiting task's Inbox item shows the agent's last reply; a typed reply is sent and the agent's next reply appears |
| `changes` | a task's Changes (own repository, edited after start): lock files listed last and folded; a file's diff has no git header, line numbers as `git diff` gives them over two hunks, one hunk row each; an untracked file shows "New file" and "No newline at end of file"; "Next file" closes the current file and opens the next, unfolding the generated group; the redraw guard (`checksBusy`) sees an open diff |
| `task-sheet` | the sheet draws the buttons hostd sends, in its order (no Run check for a task without a registered repository), and a reply box only when a reply can be sent; after Mark done the ended task offers resume and archive. A tap on a task card opens its sheet even when the task list is redrawn between the press and the release; acceptance criteria sent through the API are shown in a folded block as text (a criterion holding HTML is not rendered) |
| `verify` | a waiting task in its own worktree of the sandbox repository (registered as `demo-service`, verify command configured): the sheet offers Run check; tapped, it reads "Check running…" and is disabled until the `check.recorded` event redraws the sheet with a ✓ row marked "run by hostd" and the button back, with no reload; a run started through the API meanwhile makes the next tap a 409 shown as hostd's own message. With a `FAIL` file in the worktree (mock `checks` scenario) the hostd row is ✗ with exit 3 and its tail is the file's text, without Open Terminal, while the agent's own failure is marked "reported by agent" and keeps Open Terminal |
| `resources` | after a headless mock run the Mock card comes before the host card with its 5h window (88% left, reset time and countdown, `role="meter"`), the weekly window past its reset shown as "reset, no reading yet" without a percentage, the three tiles and no breakdown below them (no task count, model split or top tasks); the period switch asks for `period=7d` and is remembered after a reload. With `/usage/agents` answered by the test: a Claude card with no limits and an empty period ("No Claude usage today.", "Show 7 days", no tiles), a Codex card with red (6% left) and amber (27% left) windows and `1.3M` output |
| `new-task` | the form (mock agent, registered repository, worktree) makes one task on a double tap; the sheet shows the isolated worktree, Checks (pass, fail with exit code and output, unknown) and Changes; the folded "Model and effort" section offers the agent's efforts, and a task created with a model and an effort shows both in Technical details; the title field sits under the instructions with the instructions' first line as its placeholder, a typed title is kept, and the form asks for no acceptance criteria |

Each spec was checked once against the bug it guards (2026-12-09). The fixes `a2d2016`, `cfa5915`
and `8d1d487` no longer revert cleanly (the code moved on, `cfa5915`'s logic is now on the server),
so the matching lines of today's `app.js` were removed instead: without the disabled Create button
`new-task` got 2 tasks; without the outcome label, grey bar and open filter `approve` saw "Needs
approval"; without the read-all on opening a task `approve` kept 1 unread item. Not covered: the
45 s launch timeout of `a2d2016` (the sandbox's remote is local, so the fetch is never slow).

`task-sheet` once failed in CI with the sheet never opening after the card was clicked. Cause: a task
list redraw (the Work tab loading the list, or an event) that lands between the press and the release
replaces the card, so the click reaches neither card and the tap is lost. The app now holds a redraw
while a press on the list lasts. The tap spec fails without that hold (2026-12-20, sheet stays hidden),
and the original spec passed 20 times in a row with `--repeat-each=20` after the fix.

## Real Claude Code (opt-in, uses your Claude account)
```bash
GOTOOLCHAIN=local go test -tags realagent -run RealClaude -v ./tests/
```
Starts Claude Code in a sandbox with `claude_permission_mode: manual`, accepts the
workspace-trust prompt through the terminal API (↓, Enter), waits for the structured
approval of `touch hook-check-<n>.txt` (a new name each run), approves it via the API and checks the file appears; then
checks the Stop hook moves the task to WAITING_FOR_INPUT; then asks Claude to put one
single-choice question ("Red" or "Blue") through `AskUserQuestion`, checks it arrives as a question
request, that a plain approve is refused (409), answers "Blue" through
`POST /api/v1/approvals/{id}/answer` as the phone's question card does, and checks Claude's next
reply (the Inbox item's detail) carries "Blue" and the request ends `answered`; then runs a
headless task and checks provider-reported usage and cost are stored.

Last run on the build host 2026-12-20 (Claude Code 2.1.334): **passed** in 74 s — approval
`Bash "touch hook-check-<n>.txt"` (risk medium) delivered and executed; task reached
WAITING_FOR_INPUT with a provider session id; question "Which colour should the check use?"
answered "Blue" over the API and Claude replied `CHOSEN: Blue`; headless usage recorded with cost
from the stream-json result (2 in / 439 out tokens, $0.30 reported by Claude: most of it is the
cache write of the session's context).

## When a phone check is still needed
The phone's flows (connect, approve, answer a question, quick reply, new task) are covered by the
browser suite against the mock agent, and the same hook contract with the real agent by
`RealClaude` and `RealCodex`. A change therefore needs no phone check unless it touches what only
an iPhone can show:

- Web Push or the service worker (`internal/notification` push code, `apps/mobile/web/sw.js`);
- Home Screen install and standalone mode (`apps/mobile/web/manifest.json`, the `apple-*` tags in `index.html`, icons);
- how the phone reaches the host (Tailscale, TLS, `bind_address`, `app_url`).

For those, use the [Web Push checks](#web-push-checks) and the iPhone checklist. After
`deploy/launchd-agent.sh install`, the script itself confirms the deployed hostd was built from
the checkout's commit and answers `/health` ([install](install.md#keep-it-running)).

## Real Codex CLI (opt-in, uses your Codex login)
```bash
GOTOOLCHAIN=local go test -tags realagent -run RealCodex -v ./tests/
```
Starts an interactive Codex task in a sandbox with `agents.codex_approval_policy: on-request`,
answers Codex's folder-trust and "Hooks need review"
prompts through the terminal API, and checks in order: an escalated `touch hook-check-<n>.txt`
(a new name each run) surfaces as a structured approval (WAITING_FOR_APPROVAL) and runs after
approval; the Stop hook moves the task to WAITING_FOR_INPUT with a Codex session id; a new terminal
prompt moves it back to RUNNING and ends again. Then a headless `codex exec` task completes and
provider-reported token usage is stored. Costs a few cents (with a ChatGPT login: plan quota, about
37k input tokens per turn, mostly cached). Last run 2026-12-09 with codex-cli 0.174.0, after the
phase 7 refactor: **passed** in 26 s; about 74k input tokens (64k cached) and 118 output tokens in
all; headless usage 18776 in / 5 out recorded from `codex exec --json`.

Each startup prompt is answered once, so the test never picks Codex's "don't ask again" option and
no stored rule can approve the command for it. Runs before 2026-12-09 could: the terminal output
includes scrollback, the test pressed Down, Enter again on Codex's own approval dialog, and Codex
stored `prefix_rule(pattern=["touch", "hook-check.txt"], decision="allow")` in
`~/.codex/rules/default.rules`. Every later run then failed with "no structured approval request
arrived". That line can be deleted. With codex-cli 0.174.0 the PermissionRequest hook still carries the
approval (the passing run above). Codex's own terminal dialog, though, appears to open at the same
time as the hook instead of after its timeout as in 0.172.0: on 2026-12-09 it took keys 2.4 s after
the escalation request. The first answer wins, from the phone or the Terminal tab. Not measured
directly (Codex logged no hook timing).

Also run on 2026-12-02 against the user's own hostd (not a sandbox), through the public API with
the real Teams webhook and untrusted hooks in a new folder: both startup screens ("Trust this
folder?", "Hooks need review") were announced as WAITING_FOR_APPROVAL with an Inbox item and
alert before being answered; the approval, "Waiting for your input" and next-prompt steps
passed as above, and no webhook delivery was dropped.

Side effect: the test build's hook trust is stored in `~/.codex/config.toml`, so the next Codex
task started by your own hostd asks for "Hooks need review" once more.

## Not verified here
- Worktree lifecycle on a real repository (a real Claude task on `repo-a` with that repository's
  own `.worktreeinclude`): pending, it needs the user's file. The self-test and unit tests use
  sandbox repositories only. See the [roadmap](project-roadmap.md).
- FortiClient VPN, LAN-from-phone and Tailscale connectivity: configuration paths are
  implemented and documented; real connectivity must be tested in your environment.
- The browser suite runs desktop WebKit, not iOS Safari: Home Screen install, standalone mode,
  Web Push delivery, the back swipe's feel and the iOS Settings text stay on the iPhone checklist
  below.
- Native SSH client flows (key auth, fingerprint prompt) are those of your SSH app; hostd only
  reports the fingerprints and the attach command.

## Web Push checks
`hostd notify-test` checks only the Teams webhook. Push is checked with **Send test** in the
app (see [install](install.md#phone-alerts-optional)), which reports the push service's answer.

Desktop Chrome (2026-12-05, headed, real FCM, two hostd instances, throwaway browser profiles):
subscribe, Send test, Turn off; deleting the owner profile; the "no longer exists" card and
Move alerts here; a declined permission prompt leaves the old subscription; a stored tap link opens the Inbox at the
task on a page load (a navigation, not an OS cold start) and when a hidden page becomes visible;
an unreachable host shows the "go to" card; a double tap on each button sends one request; a
forced service worker registration failure shows the error card. Not run: a real HTTP 404 for
`/sw.js`, an OS-level notification click, and every iOS-only path (Home Screen install,
standalone mode, the Settings denied text).

Device checklist on the iPhone (pending; the record is in the [done list](project-roadmap-done.md), item T):
1. Enable on the host, build, `deploy/launchd-agent.sh install`; back up the database first.
   Migration `0005` applies on start.
2. Home Screen app: Turn on, then Send test. If Apple rejects the subject (`BadJwtToken`), set
   `notifications.web_push.subject: mailto:…`, restart, and retry.
3. Real alerts with the app closed and the phone locked, on Wi-Fi and then 4G: waiting for input,
   completed.
4. Tap an alert from a cold start: the Inbox opens at that task.
5. Two alerts for one task: one notification, and the second still sounds.
6. Badge count; opening the app updates it.
7. Teams receives nothing while push works. Turn alerts off on the phone: the next alert goes to
   Teams.
8. Throwaway token: subscribe a second browser with a temporary token, revoke it; no pushes arrive.

## Check results on the phone (#Y)
**Status: passed on a real phone on 2026-12-07** (the user's own hostd, Claude Code 2.1.334 and codex-cli
0.174.0, a small Go repository, all six rows below). Codex rows never show "code changed since", by design.
Before that: the automated tests, the self-test `diff` step above, and a headless Chrome run at 390 px
against a sandbox hostd with the mock `checks` scenario.

Setup notes found during the check: agents need `go` on the PATH hostd runs with (run
`deploy/launchd-agent.sh install` from a terminal where `go` works), and Codex's `workspace-write` sandbox
must be allowed to write the Go build cache (`[sandbox_workspace_write] writable_roots` in
`~/.codex/config.toml`, set to the output of `go env GOCACHE`).

Real phone check, with a Claude task on a small Go repository (a task with a working directory shows
Checks above Changes). Ask the agent to run `go test ./...` (passes), `go build ./...` (fails),
`go test ./... 2>&1 | tail -3`, then edit a file, then `git add -A && git commit -m x`, then `go test ./...`
again. On the phone, check:

| # | Check | Expected |
|---|---|---|
| 1 | `go test ./...` | pass, ✓ |
| 2 | `go build ./...` | fail, ✗ with exit code; tapping it shows the output tail; Open Terminal appears only while the session is live |
| 3 | `go test … \| tail -3` | unknown, "result unknown" |
| 4 | after the edit | the earlier rows show "code changed since" |
| 5 | after the commit and the re-run | the newest `go test ./...` row is not stale |
| 6 | a task that ran no checks | "No check result recorded" |

Rows marked "reported by agent" show what the agent reported, not what the code does. Rows marked
"run by hostd" are the repository's verify command, which hostd ran itself when Run check was tapped.

Run check on the iPhone (pending), with a task created with a registered repository whose
`workspace.repositories.<name>.verify` is set, in a worktree:

| # | Check | Expected |
|---|---|---|
| 7 | the task waits for input or has ended | Run check is among the buttons; a task without a registered repository or without a configured command has none |
| 8 | tap Run check | the button reads "Check running…" and is greyed out until the result arrives; no reload needed |
| 9 | the command passes | a ✓ row marked "run by hostd" appears; Run check is back |
| 10 | the command fails (break a test in the worktree) | a ✗ row marked "run by hostd" with the exit code; tapping it shows the output tail and no Open Terminal |
| 11 | start a run from another device, then tap Run check on a sheet opened before it | a toast with hostd's message ("a verify run is in progress…"), then the button greyed out until the run ends |

## Manual end-to-end checklist
1. Start hostd, open the web app, paste the bootstrap token → connection dot turns green.
2. Register a repo, create two Claude tasks on it → second gets a worktree.
3. Terminal tab: answer the trust prompt (↓, Enter), watch output, try Ctrl+C on a scratch task.
4. Close the browser tab, wait, reopen → tasks still running, Inbox shows missed events.
5. Stop and restart hostd → tasks keep running and are shown as live.
6. Trigger a permission prompt (e.g. `claude_permission_mode: manual`) → Inbox Approve works;
   approving the same request again is refused.
7. Chat: "danh sách task", "tình trạng máy chủ", "hủy task <id>" → asks to confirm.

# Security model

## What is protected
hostd can start AI agents and type into terminals running as **your operating-system
account**. Anyone holding a valid client token can therefore act with your account's
permissions inside the allowed repository folders, and anyone with SSH access to your
account can do anything you can. Treat tokens like SSH keys.

## Network exposure
- Binds to 127.0.0.1 by default. Other addresses require `allow_remote: true`.
- Refuses `0.0.0.0`/`::` and public IPs; accepts private, link-local and Tailscale (100.64/10).
- Remote listening requires TLS (TLS 1.2+) unless `allow_insecure_remote` is explicitly set
  for an already-encrypted segment; the alternative is an SSH tunnel to a loopback bind.
- Provider hook endpoints accept loopback peers only, plus a per-task random hook token.
  Requests relayed by a local reverse proxy (e.g. `tailscale serve`) are refused by their
  `X-Forwarded-*` / `Forwarded` / `Tailscale-User-Login` headers, since their peer is loopback
  but the client is another device.
- Proxy headers are not trusted; the TCP peer address is used for lockout and hook checks.
- Host allow-list (DNS rebinding): every request, the static files, hooks and the WebSocket
  included, must carry a `Host` that names this daemon: `localhost`, `127.0.0.1`, `[::1]`, the
  bind address, or the host of `notifications.app_url` or of an entry in
  `server.allowed_origins` (any port). Anything else gets `421`, so a web page that points its
  own DNS name at 127.0.0.1 cannot use the browser to reach hostd. Reaching a TLS listener by a
  host name needs that name in `notifications.app_url` or `server.allowed_origins`.
- Compression (BREACH-style size oracles): HTTP responses are gzip-compressed, and both
  WebSockets negotiate permessage-deflate. An attack needs all of: a network observer of the
  encrypted traffic (on the tailnet or the TLS segment), text the attacker can inject into the
  same response (e.g. through a prompt injection into an agent's reply), a secret in that response
  that redaction missed, and many repeated requests. HTTP gzip is therefore skipped for the two
  responses that mix agent-controlled text with unredacted data: terminal output
  (`/sessions/{id}/output`) and the task diff. The Inbox (`/notifications`) is compressed by
  decision (2026-12-13): its agent text is redacted and it is most of the phone's mobile data.
  The terminal WebSocket stays deflated (unredacted, as before).

## Authentication
- Single user, bearer tokens: 256-bit random, shown once, stored only as SHA-256.
- Per-device tokens; `hostd token rotate|revoke` takes effect immediately.
- 10 bad tokens from one address within 5 minutes → that address's bad tokens get `429` for
  5 minutes (malformed ones without a database lookup). A valid token is always accepted, even
  from a locked address: behind `tailscale serve` the phone shares 127.0.0.1 with every local
  process, so a local process sending bad tokens must not lock the phone out. Tokens have 256
  bits of entropy, so the lockout limits noise, not guessing. Audit: one `auth.failed` row for
  the first bad token of a window and one `auth.locked_out` row per lockout, not a row per
  attempt. A request the client cancels mid-check (the phone app navigating or going to the
  background) is still checked to the end, so its valid token never counts as a bad one. The
  windows follow the system wall clock: a clock step shifts them.
- The WebSocket authenticates in its first frame (no tokens in URLs or logs).
- Browser storage: the web client keeps its token in the browser's local storage. Browsers
  do not offer OS keychain access to web pages; a native client should use the platform's
  secure storage. Use a separate, revocable token per device.

## Process and filesystem
- hostd refuses to run as root and needs no administrator rights.
- Tasks run only inside `allowed_repository_paths` (symlinks resolved) or the managed
  worktree folder. Agents launch with argv (no shell), from a 0600 spec file deleted on read.
- Chat runs only registered commands with typed, pattern-checked parameters; no free-form
  shell. Write commands require a single-use confirmation bound to the exact arguments.
- Terminal input is limited to literal text plus a whitelist of named keys, for managed
  sessions only. Disable with `terminal.web_input_enabled: false` to require SSH.
- The Inbox quick reply (`POST /api/v1/tasks/{id}/reply`) uses the same input path: one line
  of text plus Enter, only for an interactive task that is waiting for input. The same
  switch disables it.
- Data directory and database are 0700/0600.
- Task diffs read the agent's repository without changing it. Git runs with argv only, with
  `--no-optional-locks` (no index writes), `core.fsmonitor` off, literal pathspecs, and no
  external diff or textconv programs. Every configured clean, smudge and process filter driver
  is blanked, so no repository filter runs as hostd and LFS or git-crypt files show their raw
  content (a `required` filter is relaxed instead of failing). Signature display is off, so
  the repository's `gpg.program` never runs, and missing objects of a partial clone are not
  fetched (`GIT_NO_LAZY_FETCH`). Each git call has a 20 s timeout and a 64 MB output cap.
- The fetch that refreshes a worktree's start point (`workspace.Manager.FetchRef`) reads the same
  shared repository config an agent can write, so it overrides every setting that would run a
  program: ssh is `ssh -o BatchMode=yes -o ConnectTimeout=10` whatever `core.sshCommand` says,
  upload-pack is the stock `git-upload-pack` (not `remote.<name>.uploadpack`), only ssh, https
  and local transports are allowed (`GIT_ALLOW_PROTOCOL`, which overrides even a repository's own
  `protocol.<name>.allow`, so `git://` with `core.gitProxy`, `ext::` and other remote helpers cannot run),
  `credential.helper` and `core.askPass` are blanked, and hooks, submodule fetches and automatic
  maintenance are off. Consequence: an HTTPS remote that needs a password cannot be fetched;
  the task starts from the local ref with a `base_fetch` warning. Tests in
  `internal/workspace/startpoint_test.go` plant each of these settings and check nothing runs.
- Untracked files are read through `os.Root`. A symlink is shown as its target text and is
  never followed, and a path replaced by a link between check and open is refused
  (`O_NOFOLLOW`; `O_NONBLOCK` so a FIFO cannot hang the request).
- Diff patches pass `security.Redact` (known secret shapes) before being cut at 256 KB, so a
  cut never splits a secret. Only files listed as changed can be fetched.
- Repository health checks (the `doctor` command, `IsGitRepo`, the branch read at registration) use the
  same hardened reader (since 2026-12-09; before, they ran plain git, so a `core.fsmonitor` the agent
  wrote into the shared repository config ran as hostd on `doctor`). The runner lives in
  `internal/gitexec`; `internal/workspace/health_test.go` plants a monitor and checks it does not run.
- Check fingerprints (`workspace/fingerprint.go`) use the same runner, with `git diff --no-textconv
  --no-ext-diff --no-renames` against the recorded HEAD. Each changed or untracked file is read through
  `os.Root` with `O_NOFOLLOW|O_NONBLOCK`: a symbolic link is hashed as its target text and never followed,
  and a FIFO or other special file is hashed by its mode and never opened. Files over 1 MB count by size and
  mtime. The whole fingerprint has a 3 s budget.
- Codex rollout reads (`agent/codex/rollout.go`) check the hook's `transcript_path`, which the agent
  supplies. It must resolve, after symlinks, to a regular `rollout-*.jsonl` file under `$CODEX_HOME/sessions`
  (default `~/.codex/sessions`); anything else is refused. Reads are capped at 4 MB, and lines over 1 MB are
  skipped.

### Worktree lifecycle
- Creating, restoring and removing worktrees (`git worktree add/remove/prune`, `update-ref -d`)
  use the same runner with `core.hooksPath=/dev/null`, so no repository hook runs. Each call has
  a 2-minute timeout.
- New and restored worktrees are made with `worktree add --no-checkout`, then checked out with
  `reset --hard --no-recurse-submodules` run inside the new worktree, so filter drivers are
  listed and blanked where config applies to the checkout (a driver behind
  `includeIf.onbranch:agent/**` or `includeIf.gitdir:**/worktrees/**` is not visible from the
  main checkout).
- No smudge filter runs during `worktree add` and restore (since 2026-12-06; until then
  smudge filters ran so LFS and git-crypt worktrees would work). An agent can set
  `filter.<x>.smudge` and an attributes file with `git config`, without committing anything, and
  worktree creation is the default for every task. A worktree of an LFS or git-crypt repository
  therefore holds the pointer or encrypted files; no registered repository uses either (survey
  2026-12-06). `submodule.recurse` does not make `worktree add` check out submodules (tested).
- Removal never uses `--force` and never moves files. Git refuses to remove modified or untracked
  files, and hostd refuses first. Ignored files that removal would delete are listed and must be
  confirmed with the exact `loss_hash`.
- `.worktreeinclude` copies read through `os.Root` with `O_NOFOLLOW|O_NONBLOCK`. Symbolic links
  are never followed or copied, a path swapped for a link after listing is refused, and the list
  file is read the same way and capped at 64 KB. Absolute paths, `..` and `.git` components are
  not copied.
- Copied local files (for example `.env`) live in `worktree_root` (created with mode 0700) and are
  removed with their worktree.
- A committed `.worktreeinclude` can only name files of the user's own main checkout, and they are
  copied into a folder of the same user. This is accepted, as in Claude Code and Orca: a committed
  list cannot reach anything outside the main checkout, but it can make hostd copy the user's
  gitignored local files into a worktree.
- Copy problems are shown in the Inbox redacted, and the webhook alert carries no paths.

### Observed check results
- Repository `checks` only classify commands the agent already ran. hostd never executes a
  command from this list. The only command hostd runs is a repository's `verify` command (see
  [Verify runs](#verify-runs)); those runs are stored with `source: hostd`, the ones below with
  `source: agent`.
- **Recorded, not verified.** The agent holds its task's hook token (in the launch environment), so it can
  post hook events itself. A `pass` on the phone is what the agent reported, and a forged one looks the same.
  Treat it as evidence, not as proof that the code passes.
- Stored command text: leading env assignments (and an `env` wrapper) are dropped, so their values are never
  stored. A `key=value` argument whose key contains `token`, `secret`, `password`, `authorization`, `api_key`,
  `apikey`, `private_key` or `cookie` keeps only its key, shown as `key=[REDACTED]`. The rest goes through
  `security.Redact` and is cut at 200 characters.
- Output tail (`fail` and `interrupted` only): `security.Redact` and the last 2,000 characters. A secret printed
  in a shape `Redact` does not know is kept, and shown on the phone.
- Check results are stored in the database and in the `check.recorded` event payload (kind, check text, result,
  session id, source). They are not sent to alerts, the Teams webhook or Web Push.

### Verify runs
`POST /api/v1/tasks/{id}/verify` makes hostd run `workspace.repositories.<name>.verify.command` itself in
the task's work tree, so the stored result is what hostd observed, not what the agent reported.
- **Who can start one.** Any client with a valid client token, like every other task action (start, resume,
  reply, terminal input). Agents do not get a client token; the hook endpoint (hook token) cannot start a run.
  Each run is audited as `task.verify` with the client's name as actor.
- **What it runs.** Only the command in the configuration file, which a request cannot change: a body with a
  `command` (or any other field) is refused with `400`. If a request could choose the command, every client
  token would be a remote shell on this computer, and a stolen phone token could run anything; with a fixed
  command it can only start what the owner wrote into the config file on this machine.
- **With the user's rights, without a sandbox.** The command runs as the user hostd runs as, with no sandbox:
  it can read and write what that user can and reach the network. It also runs code from the work tree the
  agent edited (test files, build scripts, a `scripts/gate.sh` the command calls), outside the agent's own
  permission prompts. So the result says that hostd ran the configured command on the work tree as it was,
  not that the agent did not change what that command runs; mark such files with `guarded_paths` to see
  changes to them in the task's diff. Only add `verify` to a repository whose work you would run yourself.
  A sandbox for the command is not part of this change.
- **Environment.** Built from an allowlist, not from hostd's environment: `PATH`, `HOME`, `USER`, `LOGNAME`,
  `SHELL`, `TMPDIR`, `LANG` and `LC_ALL`, copied when hostd has them. Nothing else reaches the command: no hook
  token (`PA_HOOK_TOKEN`, set when hostd itself was started from an agent session), no client token, no
  `TMUX`, no proxy or cloud credentials, none of hostd's settings (hostd reads those from its config file and
  flags, not from the environment). `internal/checkexec/checkexec_test.go` checks this. stdin is `/dev/null`.
- **Process.** `/bin/sh -c` at the top of the task's work tree, in a process group of its own. At the timeout
  (`timeout_seconds`, default 600, 10–3600), when hostd stops, and after the command exits, hostd kills the
  whole group, so a background process it started does not outlive the run. A process that leaves the group
  (`setsid`) is not tracked. Only the last 64 KB of output is held in memory.
- **After a crash.** While a run is in progress, `<data dir>/tasks/<task id>/verify.json` (mode 0600) records the
  group's id and its leader's start time. The next hostd reads it only once it holds its port, so a second
  hostd started by mistake (it fails to bind) never kills the running one's command. It kills that group only
  if its leader is still the same process (a reused process id has another start time), and stores the run as
  `interrupted`. The file is in hostd's data folder; anything that can write it already runs as the same user.
- **Output.** As for agent runs: on `fail` and `interrupted`, `security.Redact` and the last 2,000 characters,
  shown on the phone. The command text is redacted the same way. A run, its result and its output do not leave
  the computer (no alert, webhook or push).

## Agent permissions
- Claude Code's own permission system stays in charge. hostd never adds
  `--dangerously-skip-permissions`; `claude_permission_mode: default` leaves your setting.
- Phone approvals use Claude's PermissionRequest hook. A decision is delivered only if the
  request is pending, unexpired, matches its task, and the hook is still waiting; otherwise it
  is refused and Claude's own terminal prompt remains. Approvals are never simulated.
- Agent questions (`AskUserQuestion`) are answered, never approved: Approve alone is refused,
  and an answer must cover every question by its exact text (≤ 2,000 characters each). The
  questions sent back to Claude come from the live hook payload, not the stored copy. A
  `questions` field never replaces a command, path or URL as the reviewed target.
- The phone shows the whole target before it can be approved: the command for Bash, the file
  path for Write/Edit, the URL for WebFetch (other tools: their input as JSON). File contents
  and other arguments of Write/Edit are not shown. hostd stores the tool input and its target
  up to 8,000 bytes. The task sheet shows the whole target with its spacing and line breaks;
  characters that do not show as themselves (control and format characters such as Tab, CR,
  bidi overrides and isolates, zero-width characters and BOM; non-ASCII spaces; blank fillers;
  private-use and unassigned code points) appear as markers such as `⟨TAB⟩` or `⟨U+202E⟩`, and a
  literal `⟨` as `⟨U+27E8⟩`, so text in a command cannot pose as a marker.
- A request whose target was longer than 8,000 bytes is stored cut (`input_cut`): the server
  refuses to approve it (`409`); it can be rejected on the phone or answered in the terminal.
  Only the target counts: a Write with more than 8,000 bytes of content stays approvable, as its
  shown target (the path) is whole; its content was never shown.
- The Inbox offers quick Approve only when the whole target fits its line (one line, at most 120
  characters, nothing hidden, not cut). Otherwise the item offers Review, which opens the task.
- Risk is `high` for known dangerous commands and for anything hard to read in full: several
  lines, more than 200 characters, hidden characters, or a run of 8 or more spaces.
- Codex CLI: hostd registers its hooks per launch with `-c` overrides and never edits
  `~/.codex/config.toml`. Phone approvals work for interactive sessions only (`codex exec` never
  asks); with no answer in time, Codex's own terminal prompt remains.
  `agents.codex_approval_policy` is empty by default, which keeps your Codex setting.
- Codex hook trust: the registered hooks run `hostd hook` outside Codex's sandbox, so Codex asks
  you to review them once ("Hooks need review"). Answer in the Terminal tab with "Trust all and
  continue". Codex stores that trust in `~/.codex/config.toml`, keyed per hook event and content
  hash, and asks again when `approvals.timeout_seconds` or the hostd path changes. Until trusted,
  hooks do not run; hostd alerts you from the visible screen text (a fixed label, never the
  screen content itself) and never answers the prompt for you.
- Quiet task alert (`agents.stall_alert_minutes`): for a running interactive task with no hook
  for that long, hostd captures the visible screen once per poll and compares it with the last
  capture. Only a SHA-256 hash of the screen is kept, in memory; the screen text is not stored,
  logged or put in the Inbox item or alert, which say "No activity for N min". The alert
  changes no task state: hooks still decide state.

## Logging and audit
- Logs pass through a redacting handler (tokens, bearer headers, API keys, private keys,
  sensitive attribute names). Command history and audit details are redacted too.
- `security.Redact` masks known secret shapes: hostd client and hook tokens, `sk-…`, `Bearer …`,
  GitHub (`gh?_…`) and GitLab (`glpat-…`) tokens, PEM private keys, AWS access key ids
  (`AKIA…`/`ASIA…`), Slack tokens (`xox?-…`), JWTs, the value of an assignment whose key names a
  secret (`DB_PASSWORD=…`, `api_key: "…"`; the key stays readable) and URL credentials
  (`postgres://user:pass@` → `://[REDACTED]@`). It is best effort: other shapes are kept
  (e.g. `SECRET_KEY=…`, JSON `"password":"…"`, `redis://:pass@`). The same masking runs on diff
  patches, check output and logs, so a code line such as `token = getToken()` shows its value as
  `[REDACTED]` in the Changes view (accepted 2026-12-13).
  Notification `message` and `detail`, the task list's `last_replies` and the reply carried by a
  waiting-for-input event (`/events`, the WebSocket) pass it on every response, so items stored before a
  shape was added are masked too. This also reduces the "secret in the body" condition of a
  compression attack on the gzipped Inbox (see [Network exposure](#network-exposure)).
- `audit_logs` records auth failures, token changes, task transitions, terminal input and
  quick replies (sizes, not content), commands, approval decisions, and Web Push subscription
  changes and test sends (the push service's host name only, never the endpoint). Worktree
  copies, archive and removal outcomes, and restores are recorded without file names (counts,
  outcomes, branch names). Reading one file's task diff is recorded with its path
  (`task.diff_view`, `path=<path>`). View with `GET /api/v1/audit`.
- The agent's last reply is kept when a task starts waiting for input: redacted, at most
  4,000 characters, stored with the event and the Inbox entry. It is therefore in the
  database and in `hostd backup` copies. Redaction only removes known secret shapes, not
  other business content, so protect backups like the database itself.

## Corporate environments
- No VPN code, no VPN credentials, no tunnels or relays created by the app.
- Do not change firewall, VPN or MDM settings to make it work; if policy blocks a route,
  the connection test reports it and you should ask IT.
- No source code or telemetry is sent anywhere by hostd. Agents talk only to their own
  provider (e.g. Anthropic for Claude Code) under your existing authorisation.
- Outbound alerts are opt-in. Web Push (below) goes to the phones' push services. With
  `notifications.webhook_url` set, hostd also posts the task title, a short text for the kind of event (for approvals, the tool
  name) and ids to that https URL. With `notifications.app_url` set, each alert also carries
  a link to the task's Inbox item, made of ids only; the link does reveal the app's host name
  (e.g. the Tailscale machine and tailnet name) to the destination. Commands, paths and approval targets
  are never included. Agent output is never included, unless `notifications.include_excerpt`
  is on: then up to 280 characters of the agent's last reply (secrets masked, other content
  not filtered) go to the destination. The URL is a credential for the destination: it must
  be https, is never logged, and the config file holding it should be mode 0600. Task titles are text you wrote; do not put
  confidential details in them if the destination is not allowed to see them.

## Web Push (phone alerts)
Web Push is a second opt-in outbound destination, off by default (`notifications.web_push.enabled`).
hostd posts each alert to the push service of every phone that turned alerts on: Apple for iOS
Safari and the Home Screen app, Google (`fcm.googleapis.com`) for Chrome, and Mozilla and
Microsoft for their browsers. The Teams webhook is used only for an alert that no phone received.

### What the push services can see
| Visible to the push service | Not visible to it |
|---|---|
| Size, send time, TTL and urgency of each message | The task title, status text and any excerpt: the payload is encrypted (RFC 8291, aes128gcm) |
| Topic: the task id (32 hex digits), so queued alerts for one task collapse | Commands, paths, approval details, client tokens |
| The VAPID public key | The VAPID private key |
| The VAPID subject: `notifications.web_push.subject`, which defaults to `notifications.app_url` | |
| The phone's subscription endpoint (the device's own push address) | |

With the default subject, the push services learn the app's host name (e.g. the Tailscale
machine and tailnet name). To send an address instead, set `notifications.web_push.subject`
to `mailto:…`.

### Endpoints
- Accepted only as `https://` on port 443, on a known push host (`*.push.apple.com`,
  `*.push.services.mozilla.com`, `*.notify.windows.com`, `fcm.googleapis.com`), with no IP
  literal and no user name. Subscribe and test refuse anything else. Status and unsubscribe
  skip this check, because they only read or delete the caller's own rows.
- hostd never follows a redirect from a push service.
- An endpoint is a capability URL: anyone who holds it can send to that phone. It is stored in
  the database and never returned by the API (status returns only `subscribed`, delivery times
  and the last error), never logged, and removed from error messages.

### Subscriptions and tokens
- Each subscription belongs to the client token that registered it. Revoking a token, or
  rotating it (rotation revokes the old token), makes its subscriptions unusable: they are
  deleted before the next send, so pushes stop at once.
- A token keeps at most 10 subscriptions; the oldest is dropped.
- Subscriptions made with another VAPID key are deleted (at startup and before each send). A
  push service answering 404, 410 or `VapidPkHashMismatch` also deletes its row.

### VAPID key
- The VAPID private key (ES256) is stored in the database, in `application_settings` under
  `push.vapid_private_key`. It is created on first start with push enabled.
- `hostd backup` copies it. Protect backups like the database: anyone with the key and an
  endpoint can send to that phone.

### Lock screen
- The notification shows the task title and a fixed status text ("Waiting for your input",
  "Completed", "Needs your approval to use Bash", and so on).
- The agent's last reply is added only with `notifications.web_push.include_excerpt: true`
  (off by default). `notifications.include_excerpt` applies to the Teams webhook only.
- Alerts need the browser's notification permission. The app asks before it subscribes; if the
  user declines, nothing is subscribed. Without permission a phone shows no alert.
- Corporate networks: the Mac must reach the push services on port 443. If policy blocks them,
  alerts fall back to the Teams webhook; ask IT rather than work around the block.

## Not covered
Multi-user access, hardware-backed key storage, and protection against a compromised local
account are out of scope for this single-user MVP.

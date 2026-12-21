# Local installation

## Requirements
- macOS or Linux, your normal user account (hostd refuses to run as root)
- Go 1.26.12+ (build only), git, tmux 3.0+
- Claude Code (`claude`) logged in, for real agent tasks; Codex CLI optional (verified with
  codex-cli 0.172.0, see [Codex CLI](#codex-cli-optional); the last-reply capture and phone
  quick reply were checked with 0.173.0)

## Build and configure
```bash
go build -o bin/hostd ./cmd/hostd
mkdir -p ~/.personal-ai-workspace
cp configs/hostd.example.yaml ~/.personal-ai-workspace/config.yaml
```
Edit `~/.personal-ai-workspace/config.yaml` and list the folders agents may work in:
```yaml
workspace:
  allowed_repository_paths: [~/code]
```

## First start
```bash
./bin/hostd
```
- The database is created at `~/.personal-ai-workspace/data/workspace.db`.
- On first start a client token is written to `~/.personal-ai-workspace/bootstrap-token`
  (mode 0600). It is never printed to the log.
- Open `http://127.0.0.1:8080`, tap the connection chip, edit "This host" and paste the token.

Issue a separate token per device and revoke any you lose:
```bash
./bin/hostd token create --name phone
./bin/hostd token list
./bin/hostd token revoke <id-prefix>
./bin/hostd token rotate <id-prefix>
```

## First task
1. Work → **+ Task** → *Register repository…* (a git repo under an allowed root).
2. Choose Claude Code, a category, and mode: **interactive** (full terminal, you can type)
   or **headless** (runs to completion, reports cost).
3. The first time Claude runs in a folder it asks whether you trust it. Open the
   **Terminal** tab and answer with ↓ then Enter (the control center never answers this for you).

## Phone alerts (optional)
Alerts reach the phone while the app is closed, through Web Push. On iPhone this needs iOS
16.4 or later, and the app must be opened from its Home Screen icon.

1. On the Mac, add this to `~/.personal-ai-workspace/config.yaml` and restart hostd:
   ```yaml
   notifications:
     app_url: https://<machine>.<tailnet>.ts.net   # the address the phone uses; no path
     web_push:
       enabled: true
       # subject: mailto:you@example.com           # only if Apple rejects the default
       # include_excerpt: false                    # true adds the agent's reply to lock-screen alerts
   ```
   Without `app_url`, `web_push.subject` must be set, or hostd refuses to start. Browsers offer
   push only over https, so open the app through an https address (for example `tailscale serve`).
2. On the phone, open the app's address in Safari, tap **Share → Add to Home Screen**, then open
   **V-Agents** from the Home Screen.
3. In the app, tap the connection chip to open **Connection profiles**, scroll to
   **Alerts on this phone**, tap **Turn on** and allow notifications.
4. Tap **Send test**, then go to the Home Screen or lock the phone: iOS shows no notification
   while the app is open (the app shows its own message instead). It should arrive within seconds.

How it works:
- Push comes first. Each alert goes to every phone that turned alerts on, at the same time. The
  Teams webhook (`notifications.webhook_url`) is used only when no phone received the alert: push
  is off, no phone subscribed, or every send failed. Keep the webhook set if you want that fallback.
- The events are the same as before: approval and permission prompts, waiting for input,
  completed, failed, and a failed copy of local files into a worktree.
- The lock screen shows the task title and status. Tapping an alert opens the Inbox at that task.
- One host per phone. Alerts come from the profile where you turned them on. Other profiles show
  "Alerts on this phone go to …"; tap **Move alerts here** on the profile you want instead.
- **Turn off** in the same card stops alerts for this phone. The next alert then goes to the
  Teams webhook, if one is set.

| Symptom | Fix |
|---|---|
| "Add this app to your Home Screen" | Open the app from its Home Screen icon. iOS delivers push only there. |
| "Notifications are blocked for this app" | iOS Settings → Notifications → V-Agents (Agents if the app was added before the rename) → Allow Notifications, then tap **Turn on** again. |
| Send test shows `BadJwtToken` | Apple rejected the subject. Set `notifications.web_push.subject: mailto:you@example.com`, restart hostd, then tap **Send test** again. |
| Send test shows another refusal or a timeout | The Mac must reach `*.push.apple.com` on port 443 (and `fcm.googleapis.com` for Chrome). A firewall or VPN policy may block it: ask IT. Until then alerts go to the Teams webhook, if set. |
| "Alerts need to be turned on again: the host's key changed." | The host's VAPID key is not the one this phone subscribed with, for example after restoring a different database. Tap **Turn on**. |
| Send test says "Test sent" but nothing appears | Leave the app: iOS hides notifications from a Home Screen app while it is open. |
| The sheet shows "On" and a last error | The sheet shows the push service's last error. Tap **Send test** for its current answer. |
| "Alerts on this phone go to …" another profile | Expected: one host per phone. Tap **Move alerts here** on the profile you want. |
| hostd does not start: "notifications.web_push.enabled needs …" | Set `notifications.app_url` or `notifications.web_push.subject`. |

## Local files in worktrees
A task that runs in its own worktree gets a checkout of tracked files only, so gitignored
local files (instructions, `.env`, local config) are missing there. List the paths to copy in
`.worktreeinclude` in the **main checkout** of the repository:
```text
# Local files the agent needs (all gitignored in this repository)
CLAUDE.md
AGENTS.md
.env.local
.claude/settings.local.json
```
- One literal path per line: a file or a directory. `#` starts a comment, blank lines are
  skipped, one trailing `/` is removed.
- Globs (`* ? [`), `\`, negations (`!`), absolute paths, `..` and any `.git` component are not
  supported: the line is skipped with a warning. Write one line per path instead.
- Only paths that exist and are gitignored are copied. A tracked or non-ignored path is skipped
  ("not gitignored"); a missing path is skipped silently.
- A directory copies every regular file under it. Symbolic links are never followed or copied,
  nested repositories are skipped, existing files in the worktree are never overwritten, and file
  modes are kept.
- Caps: the list file is read up to 64 KB. More than 1,000 files or 100 MB listed in total means
  nothing is copied.
- Copying runs when a worktree is created, and again when Resume or Restart recreates a removed
  worktree. A problem never blocks the launch: the task starts, and one Inbox item lists the
  skipped paths with reasons (redacted, at most 50 lines). It also sends one alert,
  "Some local files were not copied into the worktree", without paths, to the phones or the
  Teams webhook (see [Phone alerts](#phone-alerts-optional)). The audit log records
  `worktree.include copied=N bytes=B skipped=S`.

## Where a worktree task starts
By default a task in its own worktree starts from `origin/master`, fetched first, not from whatever
the main checkout (your IDE) has checked out. The fetch goes to the remote over SSH, so the remote must
be reachable: on a corporate network (for example a company GitLab) turn the VPN on first.
- If the fetch fails, the task still starts, from the local `origin/master`. The Inbox gets a
  `worktree.warning` ("could not fetch origin/master; started from the local copy") with the reason and
  the commit used. No phone or webhook alert is sent for it.
- ssh runs in batch mode and never prompts. Its key must be loaded in the ssh agent (`ssh-add`);
  hostd under launchd gets `SSH_AUTH_SOCK` from the login session. A key with a passphrase that is not in
  the agent makes every fetch fail, and each task then starts from the local copy with a warning.
- A repository without `origin/master` starts from the main checkout's HEAD, with a
  `base_ref_missing` warning.
- A repository whose default branch is not `master` can have its own start point:
  `workspace.repositories.<registered-name>.base_ref` (for example `origin/main`). It replaces
  `default_base_ref` for tasks created in that repository, follows the same rules (fetched first,
  local copy with a warning when the fetch fails, HEAD with a `base_ref_missing` warning when the ref
  does not exist) and is checked at start: an invalid value, or `<remote>/HEAD`, stops hostd with an
  error naming the repository.
- In the new-task form, **Branch from** (under *Advanced options*, worktree only) starts a task
  elsewhere: a local branch, an `origin/…` branch or a commit. Left empty, its placeholder shows where
  the chosen repository starts. The order is **Branch from**, then the repository's `base_ref`, then
  `default_base_ref`. The form shows title, instructions and repository up front and remembers the
  previous task's agent, category, mode and repository. With no repository registered, the form
  says so and points to **Register repository…**.
- The new-task form's *Working directory* field, its "— use a directory —" choice and the
  *Start immediately* checkbox were removed from the app on 2026-12-20: every task was created
  with a registered repository and started at once. The form always starts the task. The API
  still accepts `working_dir` and `start` (see [api.md](api.md)).

```yaml
workspace:
  default_base_ref: ""          # off: a new worktree starts from the main checkout's HEAD, no fetch
  default_isolation: worktree   # auto | worktree | none
  auto_archive_after_days: 7    # 0 = off
  repositories:
    <registered-name>:
      isolation: auto           # this repository keeps the first task in the main checkout
      base_ref: origin/main     # this repository's new worktrees start from origin/main
```

Once an hour hostd archives finished tasks (completed, failed or cancelled) that have had no
activity for `auto_archive_after_days` days, as the user `system` in the audit log. It removes a
task's worktree only when that deletes nothing; a task whose worktree has uncommitted work, files
found only there, or a pending approval is left as it is, with no Inbox entry. Resume brings an
archived task and its worktree back.

## Claude plan limits in every session (optional)
hostd's own Claude tasks report the 5-hour and weekly limits through their status line. To get
them from every Claude Code session on this Mac (terminal, IDE), make `hostd statusline` your
global status line and keep your own line behind it:

1. In `~/.personal-ai-workspace/config.yaml`, name your current status line command (from
   `~/.claude/settings.json`) so hostd's tasks keep showing it:
   ```yaml
   agents:
     claude_statusline_command: node ~/.claude/statusline.cjs
   ```
2. In `~/.claude/settings.json`, replace the `statusLine` command (use your hostd path and
   data directory):
   ```json
   "statusLine": {
     "type": "command",
     "command": "~/.personal-ai-workspace/bin/hostd statusline --limits-file ~/.personal-ai-workspace/claude-statusline-limits.json --run 'node ~/.claude/statusline.cjs'",
     "padding": 0
   }
   ```
Your line prints as before. After each Claude reply the line writes only the two windows'
numbers to that file; hostd reads it every minute, so the phone's Claude card is at most about a
minute behind. Use on claude.ai counts in the windows but shows only with the next Claude Code
reply.

## Codex CLI (optional)
- Log in to `codex` as usual. hostd registers its hooks for each Codex launch, so no Codex
  config edits are needed; your own `notify` setting keeps working.
- First Codex task: the Terminal tab may show **Hooks need review**. Choose **Trust all and
  continue** once. Until it is trusted, hooks do not run; hostd recognises the screen (and
  Codex's "Trust this folder?") and moves the task to WAITING_FOR_APPROVAL with an Inbox item
  (Open terminal) and an alert, then back to RUNNING once you answer.
  It asks again if `approvals.timeout_seconds` or the hostd path changes.
- Optional approval policy in `~/.personal-ai-workspace/config.yaml`:
  ```yaml
  agents:
    codex_approval_policy: on-request   # empty (default) keeps your Codex setting; or on-failure, never
  ```
  Codex 0.172 rejects `untrusted`.

## Keep it running
Run hostd under your login session as your normal account, so it starts at login and comes
back if it exits. Without that, a crash, logout or reboot leaves the phone with a blank page
and no alerts. Stopping hostd does not stop agents: they keep running in tmux and are
re-attached on the next start.

On macOS, use the launchd user agent (no admin rights needed):
```bash
deploy/launchd-agent.sh install     # after every rebuild, too
deploy/launchd-agent.sh status
deploy/launchd-agent.sh uninstall
```
`install` copies `bin/hostd` to `~/.personal-ai-workspace/bin/hostd` (launchd agents may not
read `~/Documents`, `~/Desktop` or `~/Downloads`), stops a hostd started by hand (only the
listening daemon, never the agents), and writes `~/Library/LaunchAgents/com.personal-ai-workspace.hostd.plist`
with `RunAtLoad` and `KeepAlive`. Output goes to `~/.personal-ai-workspace/hostd.log`.

`install` refuses a `bin/hostd` built from another commit than the checkout's `HEAD` (rebuild
with `go build -o bin/hostd ./cmd/hostd`), and warns when the build includes uncommitted
changes. After starting it waits up to 20 s for the new hostd to answer `/health`; if it does
not, it prints the last log lines and exits 1, since launchd would otherwise keep restarting a
binary that fails on start.

Agents get the PATH of the terminal where you ran `install`, so they find the same commands you do
(tmux, git, claude, codex, and the go, npm, cargo, … their builds and tests need). Only absolute paths to
existing directories are kept. It is a snapshot: after installing a tool or switching versions (`gvm
use`, `nvm use`), run `deploy/launchd-agent.sh install` again, from a terminal where the command works.
Other environment variables (such as `JAVA_HOME`) are not passed on. A check that fails with
`command not found` (exit 127) usually means the tool was missing from that PATH. Because the hostd path
changes, Codex asks for the one-time hook trust again on its next task. On Linux, use an
equivalent `systemd --user` unit.

Sleep: a sleeping Mac pauses every agent and is unreachable from the phone. With
`power.keep_awake: true` (default) hostd holds a macOS `caffeinate -i -s` assertion while any
task is running or waiting for you, and releases it when none are; the Resources tab shows
the state. The display may still turn off. Closing a laptop lid without an external display
still sleeps the Mac. A task left waiting for input keeps the Mac awake, so close tasks you
are done with: **Mark done** (task → COMPLETED) when the work is finished, **Cancel** when
it is abandoned.

## Backup and restore
```bash
./bin/hostd backup --out ~/backups/workspace-$(date +%F).db
# stop hostd first:
./bin/hostd restore --from ~/backups/workspace-2026-11-29.db
```
Restore checks the file's integrity and keeps the previous database beside it.
Backups hold the agent's last reply kept with each waiting-for-input item (redacted, at most
4,000 characters), and the Web Push private key, so store them like the database itself. After
a restore with a different key, a phone shows "Alerts need to be turned on again": tap **Turn on**.

## Uninstall
Stop hostd, `tmux -L personal-ai-workspace kill-server` (ends managed agents), and delete
`~/.personal-ai-workspace`.

# Local installation

## Requirements
- macOS or Linux, your normal user account (hostd refuses to run as root)
- Go 1.25+ (build only), git, tmux 3.0+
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
  skipped paths with reasons (redacted, at most 50 lines). It also sends one webhook alert,
  "Some local files were not copied into the worktree", without paths. The audit log records
  `worktree.include copied=N bytes=B skipped=S`.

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
with `RunAtLoad` and `KeepAlive` and a PATH that includes where tmux, git, claude and codex
were found. Output goes to `~/.personal-ai-workspace/hostd.log`. Because the hostd path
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
4,000 characters), so store them like the database itself.

## Uninstall
Stop hostd, `tmux -L personal-ai-workspace kill-server` (ends managed agents), and delete
`~/.personal-ai-workspace`.

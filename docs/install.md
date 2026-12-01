# Local installation

## Requirements
- macOS or Linux, your normal user account (hostd refuses to run as root)
- Go 1.25+ (build only), git, tmux 3.0+
- Claude Code (`claude`) logged in, for real agent tasks; Codex CLI optional (verified with
  codex-cli 0.172.0, see [Codex CLI](#codex-cli-optional))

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

## Codex CLI (optional)
- Log in to `codex` as usual. hostd registers its hooks for each Codex launch, so no Codex
  config edits are needed; your own `notify` setting keeps working.
- First Codex task: the Terminal tab may show **Hooks need review**. Choose **Trust all and
  continue** once. Until it is trusted, hooks do not run and the task stays RUNNING with no alerts.
  It asks again if `approvals.timeout_seconds` or the hostd path changes.
- Optional approval policy in `~/.personal-ai-workspace/config.yaml`:
  ```yaml
  agents:
    codex_approval_policy: on-request   # empty (default) keeps your Codex setting; or on-failure, never
  ```
  Codex 0.172 rejects `untrusted`.

## Keep it running
Run hostd under your login session (e.g. a launchd user agent or `systemd --user` unit) as
your normal account. Stopping hostd does not stop agents: they keep running in tmux and are
re-attached on the next start.

## Backup and restore
```bash
./bin/hostd backup --out ~/backups/workspace-$(date +%F).db
# stop hostd first:
./bin/hostd restore --from ~/backups/workspace-2026-11-29.db
```
Restore checks the file's integrity and keeps the previous database beside it.

## Uninstall
Stop hostd, `tmux -L personal-ai-workspace kill-server` (ends managed agents), and delete
`~/.personal-ai-workspace`.

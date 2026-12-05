# Personal AI Agent Control Center

A local-first, single-user control center for AI coding agents (Claude Code, Codex CLI)
running on your own computer. One Go process (`hostd`) runs agents in persistent tmux
sessions, records everything in SQLite, streams events over WebSocket and serves a
phone-first web app with five tabs: **Work · Terminal · Resources · Chat · Inbox**.

No cloud services, no message broker, no database server. Reach it from your phone over
localhost, your LAN, an existing corporate VPN (e.g. FortiClient), Tailscale, or an SSH tunnel.

## Quick start (localhost)

```bash
# requirements: Go 1.25+, tmux, git; claude (Claude Code) for real agents
go build -o bin/hostd ./cmd/hostd
mkdir -p ~/.personal-ai-workspace
cp configs/hostd.example.yaml ~/.personal-ai-workspace/config.yaml
# edit: workspace.allowed_repository_paths: [~/code]
./bin/hostd                      # listens on http://127.0.0.1:8080
cat ~/.personal-ai-workspace/bootstrap-token   # paste into the app's connection profile
open http://127.0.0.1:8080
```

## What works

| Area | Status |
|---|---|
| Go daemon, YAML config, SQLite (WAL) + migrations, backup/restore | working, tested |
| Token auth (hashed, rotate, revoke, lockout), audit log, secret redaction | working, tested |
| Tasks: create / start / queue / cancel / resume / archive, 8-state lifecycle | working, tested |
| Persistent tmux sessions, worktree isolation (`.worktreeinclude` copies local files in; removal on archive only with confirmation), restart recovery | working, tested (real tmux) |
| Claude Code adapter: hooks → events, phone approvals, usage | **verified with real Claude Code** |
| Codex CLI adapter: hooks → events, phone approvals (interactive), resume, usage (headless) | **verified with codex-cli 0.172.0**; one-time hook trust in Codex ([install](docs/install.md#codex-cli-optional)) |
| Event bus, WebSocket replay/reconnect/ack, Inbox | working, tested |
| Chat commands (English + Vietnamese), validation, confirmations | working, tested |
| Resource monitor with thresholds (shown in the Resources tab, not sent to the Inbox or chat), usage tracker | working, tested |
| Web Push alerts to the phone while the app is closed (`notifications.web_push`) | working; checked on an iPhone (Home Screen app) and in desktop Chrome, 2026-12-05 |
| Alerts to a chat webhook (e.g. Teams), the fallback when push reaches no phone | working, tested; verified with a real Teams flow via `hostd notify-test` |
| Mobile client | **phone-first web app** (Flutter SDK was not available; see below) |

See [docs/product-requirements.md](docs/product-requirements.md) for the full status against the
spec, including gaps.

## Documentation

- [Installation](docs/install.md) · [Connectivity: LAN, FortiClient VPN, Tailscale, SSH tunnel](docs/connectivity.md)
- [Architecture](docs/architecture.md) · [REST & WebSocket API](docs/api.md)
- [Security](docs/security.md) · [Testing](docs/testing.md) · [Mechanics sheet](MECHANICS.md)
- [Roadmap and backlog](docs/project-roadmap.md)

## Commands

```text
hostd [serve] [--config FILE]           run the daemon
hostd token create --name phone         issue a client token (shown once)
hostd token list | revoke ID | rotate ID
hostd backup --out FILE                 consistent database copy
hostd restore --from FILE               restore (stop hostd first)
hostd notify-test                       send a sample alert to notifications.webhook_url
hostd --self-test report.json           sandboxed end-to-end check (mock agent)
hostd --screenshot shot.png             render the Work tab from a sandbox run
```

## Why a web app instead of Flutter

The spec asks for Flutter, but no Flutter SDK was installed on the build machine, so a native
app could not be built or tested. The web client in `apps/mobile/web` is served by `hostd`,
works on any phone browser (add to home screen), and uses only the public API, so a Flutter
client can be added later without backend changes. Browsers cannot open raw SSH connections:
the Terminal tab drives managed tmux sessions through the authenticated API and shows the
exact `ssh … tmux attach` command (plus host key fingerprints) for any native SSH app.

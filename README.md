<img src="apps/mobile/web/icon.svg" alt="V-Agents icon" width="96">

# V-Agents

Run AI coding agents on your own computer and supervise them from your phone: see what each agent
is doing, approve or reject its requests, answer it when it waits for you, and open its terminal.

Claude Code and Codex CLI are supported today. Other agents plug in through one adapter
interface; see [Adding an agent](CONTRIBUTING.md#adding-an-agent).

Everything runs on your computer in one Go program, `hostd`. Agents live in tmux sessions, so they
keep running when you close the app. History is kept in SQLite. The phone app is a web page served
by hostd, so there is nothing to install from an app store. No cloud service, no account.

<img src="docs/assets/screenshot-work.png" alt="The Work tab on a phone: one task running, two waiting for approval" width="300">

## What you need

| | |
|---|---|
| Computer | macOS (tested daily) or Linux (not tested yet). Your normal user account: hostd refuses to run as root |
| To build | Go 1.26.12 or newer, git |
| To run | tmux 3.0 or newer |
| Agents | Claude Code (`claude`), installed and logged in. Codex CLI (`codex`) is optional |
| Phone | Any modern browser. Alerts while the app is closed need an HTTPS address (see [Use it from your phone](#use-it-from-your-phone)) and, on iPhone, iOS 16.4 or later |

On macOS with Homebrew: `brew install go tmux`.

## Install and run

**1. Get the code and build it**

```bash
git clone https://github.com/vietnguyen87/v-agents.git
cd v-agents
go build -o bin/hostd ./cmd/hostd
```

**2. Create the config**

```bash
mkdir -p ~/.personal-ai-workspace
cp configs/hostd.example.yaml ~/.personal-ai-workspace/config.yaml
```

Open `~/.personal-ai-workspace/config.yaml` and list the folders that agents may work in. Tasks can
only run inside these folders:

```yaml
workspace:
  allowed_repository_paths: [~/code]
```

Each task works in its own git worktree, started from `origin/master` (fetched first). If your
repositories use `main`, also set `default_base_ref: origin/main` under `workspace`.

**3. Start hostd**

```bash
./bin/hostd                # serves http://127.0.0.1:8080
```

On the first start, hostd writes a client token to `~/.personal-ai-workspace/bootstrap-token`.

**4. Open the app**

Open <http://127.0.0.1:8080> in a browser on the same computer. Tap the connection chip at the top
right ("Not connected"), edit **This host** and paste the token:

```bash
cat ~/.personal-ai-workspace/bootstrap-token
```

**5. Check the install (optional)**

```bash
./bin/hostd --self-test /tmp/v-agents-selftest.json
```

This runs a sandbox with a built-in mock agent: its own data folder, tmux server and git
repository, no AI provider contacted. It prints nothing and exits with 0 when every step passed;
the report lists each step.

## Your first task

1. **Work** → **+ Task** → *Register repository…*: pick a git repository inside an allowed folder.
2. Choose Claude Code, a category and a mode: **interactive** (a full terminal you can type into)
   or **headless** (runs to the end and reports the cost).
3. The first time Claude runs in a folder, it asks whether you trust it. Open the **Terminal** tab
   and answer with ↓ then Enter. V-Agents never answers this for you.

Codex: on its first task the Terminal tab may show **Hooks need review**. Choose **Trust all and
continue** once ([details](docs/install.md#codex-cli-optional)).

## Use it from your phone

hostd listens on `127.0.0.1` only. The simplest way to reach it from a phone is
[Tailscale](https://tailscale.com) (free for personal use): hostd stays on localhost, and Tailscale
publishes it on your private network with HTTPS.

1. Install Tailscale on the computer and on the phone, and log in to the same account. In the
   Tailscale admin console, open **DNS** and turn on **MagicDNS** and **HTTPS Certificates**.
2. On the computer:
   ```bash
   tailscale serve --bg 8080   # https://<machine>.<tailnet>.ts.net → http://127.0.0.1:8080
   tailscale serve status      # must say "(tailnet only)"; never use `tailscale funnel`
   ```
   On macOS, if `tailscale` is not found, use `/Applications/Tailscale.app/Contents/MacOS/Tailscale`.
3. Add that address to `~/.personal-ai-workspace/config.yaml` and restart hostd. hostd refuses
   requests for host names it does not know, so this step is required:
   ```yaml
   notifications:
     app_url: https://<machine>.<tailnet>.ts.net
   ```
4. Create a token for the phone (shown once): `./bin/hostd token create --name phone`.
5. On the phone, open `https://<machine>.<tailnet>.ts.net`. On iPhone, tap **Share → Add to Home
   Screen** and open **V-Agents** from the Home Screen: it keeps its own storage, separate from
   Safari. Tap the connection chip, add a profile of type *Tailscale* with the MagicDNS name as
   host, protocol https, port blank, and paste the phone token.
6. Optional: alerts on the phone while the app is closed. See
   [Phone alerts](docs/install.md#phone-alerts-optional).

Other routes (home Wi-Fi with your own certificate, a company VPN, an SSH tunnel) are in
[Connectivity](docs/connectivity.md).

## Keep it running

On macOS, run hostd as a launchd user agent: it starts at login and restarts if it exits. No admin
rights needed.

```bash
deploy/launchd-agent.sh install    # run again after every rebuild
deploy/launchd-agent.sh status
```

Stopping hostd never stops the agents: they keep running in tmux and are picked up again on the
next start. While a task is running or waiting for you, hostd keeps the Mac from going to sleep
(`power.keep_awake`). Closing a laptop lid still puts it to sleep. On Linux, use an equivalent
`systemd --user` unit. Details: [Keep it running](docs/install.md#keep-it-running).

## What works

| Area | Status |
|---|---|
| Go daemon, YAML config, SQLite (WAL) + migrations, backup/restore | working, tested |
| Token auth (hashed, rotate, revoke, lockout), audit log, secret redaction | working, tested |
| Tasks: create / start / queue / cancel / resume / archive, 8-state lifecycle | working, tested |
| Persistent tmux sessions, worktree isolation (`.worktreeinclude` copies local files in; removal on archive only with confirmation), restart recovery | working, tested (real tmux) |
| Claude Code adapter: hooks → events, phone approvals, usage | **verified with real Claude Code** |
| Codex CLI adapter: hooks → events, phone approvals (interactive), resume, usage and plan limits | **verified with codex-cli 0.172.0**; one-time hook trust in Codex ([install](docs/install.md#codex-cli-optional)) |
| Event bus, WebSocket replay/reconnect/ack, Inbox | working, tested |
| Chat commands (English + Vietnamese), validation, confirmations | working, tested |
| Resource monitor with thresholds (shown in the Resources tab, not sent to the Inbox or chat), usage tracker | working, tested |
| Web Push alerts to the phone while the app is closed (`notifications.web_push`) | working; checked on an iPhone (Home Screen app) and in desktop Chrome |
| Alerts to a chat webhook (e.g. Teams), the fallback when push reaches no phone | working, tested; verified with a real Teams flow via `hostd notify-test` |
| Phone app: web app served by hostd, five tabs (Work · Terminal · Resources · Chat · Inbox), works in any phone browser | working; checked on an iPhone over Tailscale (Wi-Fi and 4G) |

The Terminal tab types into the agents' tmux sessions through the authenticated API. A browser
cannot open SSH connections itself, so for a full SSH session the tab shows the
`ssh … tmux attach` command for any SSH app. Full status against the spec, including gaps:
[product requirements](docs/product-requirements.md).

## Commands

Run them from the repository folder as `./bin/hostd …`.

```text
hostd [serve] [--config FILE]           run the daemon
hostd token create --name phone         issue a client token (shown once)
hostd token list | revoke ID | rotate ID
hostd backup --out FILE                 consistent database copy
hostd restore --from FILE               restore (stop hostd first)
hostd notify-test                       send a sample alert to notifications.webhook_url
hostd --self-test report.json           sandboxed end-to-end check (mock agent)
hostd --screenshot shot.png             draw hostd's dashboard image from a sandbox run (not the web app)
hostd --sandbox-serve                   test sandbox for the browser suite (mock agent by default)
```

Quality gate: `scripts/gate.sh fast` before a commit, `scripts/gate.sh full` (what CI runs) before a push;
see [Testing](docs/testing.md).

## Documentation

- [Installation](docs/install.md) · [Connectivity: LAN, company VPN, Tailscale, SSH tunnel](docs/connectivity.md)
- [Architecture](docs/architecture.md) · [REST & WebSocket API](docs/api.md)
- [Security](docs/security.md) · [Testing](docs/testing.md) · [Mechanics sheet](MECHANICS.md)
- [Roadmap and backlog](docs/project-roadmap.md)

## Uninstall

```bash
deploy/launchd-agent.sh uninstall                  # if you installed the launchd agent
tmux -L personal-ai-workspace kill-server          # ends the agents V-Agents started
rm -rf ~/.personal-ai-workspace                    # config, database, tokens, worktrees
```

Back up first (`./bin/hostd backup --out FILE`) if you may want the history again. Worktrees under
`~/.personal-ai-workspace/worktrees` are deleted with the folder, including uncommitted work.

## Contributing

Issues and pull requests are welcome; see [CONTRIBUTING.md](CONTRIBUTING.md). Report security
problems privately as described in [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)

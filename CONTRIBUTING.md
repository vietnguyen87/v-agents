# Contributing to V-Agents

Thanks for your interest. Bug reports, docs fixes and pull requests are all welcome. For a larger
change, open an issue first so we can agree on the shape before you spend time on it.

## Set up

You need Go 1.26.12 or newer, git and tmux 3.0 or newer. The browser suite also needs Node.js (CI uses
24); Playwright installs WebKit on its first run.

```bash
git clone https://github.com/vietnguyen87/v-agents.git
cd v-agents
go build -o bin/hostd ./cmd/hostd
```

You do not need a Claude or Codex account to develop: every automated test uses the built-in mock
agent. To click through the phone app with fake tasks, run the test sandbox and open the URL it
prints, with the token it prints:

```bash
./bin/hostd --sandbox-serve
```

It uses a temporary data folder, its own tmux server and a temporary git repository, and removes
them when you stop it (Ctrl-C).

## Check your change

```bash
scripts/gate.sh fast   # go vet + unit tests, ~10-20 s: before each commit
scripts/gate.sh full   # + end-to-end and browser suites, ~70 s: what CI runs on every PR
```

Tests that talk to the real Claude Code or Codex CLI are opt-in (build tag `realagent`) and use
your own login; see [docs/testing.md](docs/testing.md). Run them only when you change an agent
adapter.

## How the code is organised

- `cmd/hostd`: the CLI and the hook client agents call.
- `internal/`: one package per feature, ports and adapters. Core packages hold rules only and
  talk to the outside through the interfaces in their `ports.go`; adapters (`storage/sqlite`,
  `session`, `gitexec`, `agent/*`, `notification/*`) implement them. `internal/archtest` fails
  the build if a core package imports an adapter, `gin`, `gorm`, `os/exec` or `net/http`.
- `apps/mobile/web`: the phone app, plain HTML, CSS and JavaScript embedded into the binary. No
  build step.
- `migrations/`: SQLite migrations, applied in order at start.

[docs/architecture.md](docs/architecture.md) explains the layers, the task lifecycle and how
approvals flow; [docs/api.md](docs/api.md) is the REST and WebSocket contract the phone app uses.

## Adding an agent

Each agent is an adapter in its own package under `internal/agent/` that implements
`agent.Provider` (`internal/agent/provider.go`): detect the installed executable, launch it in a
tmux session, and report usage. Agent state (approvals, questions, finished commands) comes from
the agent's own hook or event interface, not from scraping its screen. Use these as references:

- `internal/agent/claude` and `internal/agent/codex`: the two real adapters.
- `internal/agent/mock`: the deterministic test agent every automated test uses.

A provider declares what it supports in `agent.Capabilities` (structured events, approval from
the phone, usage). An agent without structured events still runs and can be driven from the
Terminal tab, but the phone shows less of what it is doing. Providers are registered in
`internal/app/app.go`. Open an issue first to agree on how the agent reports approvals and
questions.

## Pull requests

- Branch from `main` and open the PR against `main`. Keep one change per PR.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/):
  `feat(web): …`, `fix(task): …`, `docs: …`, `refactor(api): …`, `test(browser): …`.
- Add or update tests with the behaviour they cover; a bug fix comes with a test that fails
  without it.
- Update the docs in the same PR when behaviour, config, commands or the API change.
- Changes to authentication, approvals, the hook protocol, or what leaves the computer need a
  note on the security impact, and an update to [docs/security.md](docs/security.md) if the
  model changes.

## Reporting security issues

Do not open a public issue; see [SECURITY.md](SECURITY.md).

## License

By contributing, you agree that your contributions are licensed under the [MIT License](LICENSE).

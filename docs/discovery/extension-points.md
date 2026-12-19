# Extension points: model choice, acceptance criteria, checks run by hostd

References: commit `6e4b179b8dd8ed7adea2b90f80fb6c0aad644ce6` (`git rev-parse HEAD`), as `path:line`. Read [task-lifecycle.md](task-lifecycle.md) first: it maps today's flow. This document maps where three planned changes would attach. It implements nothing, and it does not decide anything: open choices are under [Decisions for the owner](#decisions-for-the-owner).

- **A**: an optional model and reasoning effort per task (roadmap item N, `docs/project-roadmap.md:423-429`).
- **B**: acceptance criteria stored on a task and sent to the agent in its prompt.
- **C**: a check command that hostd runs itself in a task's work tree, so the result does not depend on what the agent reports.

## Shared facts

- **The task row and the domain type must match field for field.** `TaskRepo.Get` converts with `domain.Task(row)` (`internal/storage/sqlite/task_repo.go:33`), so a new column needs the same field, in the same order, in `taskRow` (`internal/storage/sqlite/rows.go:35-64`) and `domain.Task` (`internal/domain/task.go:57-86`).
- **The create request is the API body.** `Server.createTask` binds JSON straight into `task.CreateRequest` (`internal/api/handlers.go:189-201`, `internal/task/lifecycle.go:36-49`). A field added there is an API field. The response is `TaskDTO` (`internal/api/dto.go:16-49`), filled by `toTaskDTO` (`internal/api/dto.go:52-62`).
- **Migrations** are numbered SQL files applied in order (`migrations/migrations.go:1-8`); the newest is `0008`. `0006_task_base_ref.sql` is the pattern for a new task column. If A and B land as separate pull requests, each takes the next free number when it merges.
- **Value validation**: `domain.ValidateRef` (`internal/domain/ref.go:13-15`) refuses values git could read as an option. Agents launch with argv, never a shell (`docs/security.md:54-55`), but a value starting with `-` could still be read as a flag by the agent CLI.
- **The web form** is built in `apps/mobile/web/app.js:677-695` (Advanced options) and sent by `submitTask` (`apps/mobile/web/app.js:748-765`). The task sheet's Technical details show the agent at `apps/mobile/web/app.js:300`.

## A. Model and reasoning effort per task

### Installed CLIs (run on this machine, 2026-12-19)

```
$ claude --version
2.1.334 (Claude Code)
$ claude --help
  --effort <level>                      Effort level for the current session
                                        (low, medium, high, xhigh, max)
  --model <model>                       Model for the current session. Use an
                                        alias for the latest model (e.g.
                                        'fable', 'opus', or 'sonnet') or a
                                        model's full name.
$ codex --version
codex-cli 0.177.3
$ codex --help            (the same two entries appear in `codex exec --help`; `-m` and `-c` also in `codex resume --help` and `codex exec resume --help`)
  -c, --config <key=value>
          Deprecated. Override a legacy configuration key.
          Prefer a dedicated flag or set the key in `config.toml`. Use dotted paths for nested keys.
          Values are parsed as TOML or, if parsing fails, as literal strings.
  -m, --model <MODEL>
          Model the agent should use
$ codex exec --help
      --remote <ADDR>
          Connect to an existing app server. Explicit --model and -c model_reasoning_effort
          overrides update the remote thread for this turn and subsequent turns; omitted settings
          are inherited from the server
```

- **Claude Code**: `--model <model>` and `--effort <level>`, with levels `low, medium, high, xhigh, max`.
- **Codex**: `-m, --model <MODEL>`. **Codex has no dedicated reasoning-effort flag.** The only way the help names is `-c model_reasoning_effort=<value>`, through `-c`, which this version marks deprecated. The help lists no allowed values. `-p, --profile` (a config file layered on the user's) is another way, not checked.
- Side finding: hostd already passes the Codex hooks and the approval policy through the same deprecated `-c` (`internal/agent/codex/codex.go:83-87`). The realagent Codex test last passed with 0.174.0 (`docs/testing.md`), not 0.177.3.
- Not checked by running: that either CLI accepts these flags together with `--resume` / `resume`, and which values Codex accepts.

### Where it attaches

| Layer | Place | Change |
|---|---|---|
| Domain | `internal/domain/task.go:57-86` | add `Model`, `Effort` to `Task` |
| Storage | `internal/storage/sqlite/rows.go:35-64` | the same fields on `taskRow` |
| Migration | `migrations/0009_…sql` | `ALTER TABLE tasks ADD COLUMN model TEXT NOT NULL DEFAULT ''` and the same for `effort` (`''` = the agent's own default) |
| Create | `internal/task/lifecycle.go:36-49`, `:52-167` | fields on `CreateRequest`; trim and validate next to the isolation check (`:79-83`); copy into `t` (`:150-155`); add to the `task.create` audit line (`:159-160`) |
| Launch port | `internal/agent/provider.go:38-49` | `Model`, `Effort` on `LaunchRequest` |
| Launch | `internal/task/lifecycle.go:321-324` | pass `t.Model`, `t.Effort`. `Resume` (`:480`) relaunches through the same call, so a resumed task gets them too unless the code says otherwise |
| Claude | `internal/agent/claude/claude.go:114-117` | append `--model`, `--effort` before `--` |
| Codex | `internal/agent/codex/codex.go:81-87` | `-m` (after `exec`/`resume` or global; the help lists it in every form) and `-c model_reasoning_effort=…` next to the approval policy, quoted with `tomlString` |
| Capabilities | `internal/agent/provider.go:24-35` | optional: say which provider takes an effort and which values, so the form can offer them (`GET /providers/:id/capabilities`, `internal/api/server.go:104`) |
| API out | `internal/api/dto.go:16-62` | `model`, `effort` on `TaskDTO` |
| Mock | `internal/agent/mock` | ignores both; every automated test uses it |

- **API fields**: `POST /api/v1/tasks` gains optional `model` and `effort`; every task response gains `model` and `effort` (`""` = agent default).
- **Web app**: two inputs (or selects) under Advanced options (`apps/mobile/web/app.js:681-692`), remembered with the other defaults (`apps/mobile/web/app.js:762`); shown in Technical details (`apps/mobile/web/app.js:300`).
- **Tests** (suites from `docs/testing.md`): `internal/agent/claude` (argv with and without the flags, resume); `internal/agent/codex` (golden argv order with `-m` and the `-c` override); `internal/task` (create validation, values carried to `LaunchRequest`); `internal/api` (create body and response); `internal/storage/sqlite` (migration on an existing database, round trip); `tests/browser` `new-task` (fields sent); optionally the `realagent` tests, which cost real tokens.
- **Docs**: `docs/api.md` (Tasks table), `docs/architecture.md` (Agent execution, `:114`), `docs/testing.md` (suite rows for claude and codex), `docs/project-roadmap.md` (item N).

## B. Acceptance criteria in the task and its prompt

### Where it attaches

| Layer | Place | Change |
|---|---|---|
| Domain, storage | `internal/domain/task.go:57-86`, `internal/storage/sqlite/rows.go:35-64` | `AcceptanceCriteria` field (one text, or a list: see decisions) |
| Migration | `migrations/0009_…sql` or `0010` | `ALTER TABLE tasks ADD COLUMN acceptance_criteria TEXT NOT NULL DEFAULT ''` (a JSON array if stored as a list) |
| Create | `internal/task/lifecycle.go:36-49`, `:52-59`, `:150-155` | field on `CreateRequest`; a length limit next to the description's 20000 (`:57-59`); copy into `t` |
| Prompt | `internal/workspace/workspace.go:176-198` (`BuildPrompt`) | add a criteria section after the description (`:184-187`) and before the hand-off instruction (`:191-196`); the hand-off text is at `:131` |
| Prompt call | `internal/task/lifecycle.go:395-400` (`promptFor`) | no change for a new session. A resumed session gets an empty prompt (`:396-397`), so criteria added or changed later never reach a resumed agent |
| API out | `internal/api/dto.go:16-62` | `acceptance_criteria` on `TaskDTO` |

- Today the request is never changed after the insert (`task-lifecycle.md`, question a). Editing criteria after creation would be the first update of the request text: a new store method beside `internal/storage/sqlite/task_repo.go:105-167`, a route, and an audit action.
- **API fields**: `POST /api/v1/tasks` gains optional `acceptance_criteria`; task responses carry it.
- **Web app**: a textarea under Instructions (`apps/mobile/web/app.js:679`); the task sheet shows it beside Description (`apps/mobile/web/app.js:296`). `submitTask` sends every form field already (`apps/mobile/web/app.js:749-750`).
- **Tests**: `internal/workspace` (`BuildPrompt` is tested in `workspace_test.go`: criteria present, absent, order); `internal/task` (length limit, stored, prompt on first launch, empty on resume); `internal/api` (create body, response); `internal/storage/sqlite` (migration, round trip); `tests/browser` `new-task`; `tests` E2E only if the mock agent is taught to echo the criteria.
- **Docs**: `docs/api.md` (Tasks table), `docs/architecture.md` (Agent execution: what the prompt holds), `docs/testing.md`, `docs/project-roadmap.md` (new item). `docs/security.md` needs no change if the criteria are treated like the description: user text in the agent's prompt, never run by hostd.

## C. A check command that hostd runs itself

### Today

Every `check_runs` row comes from the agent's hooks or transcript (`migrations/0008_check_runs.sql:1-2`, `internal/task/checks.go:29-135`). hostd only classifies the text (`internal/check/classify.go:45`) and takes a work-tree fingerprint (`internal/task/checks.go:139-157`). It runs no check command.

### Dependency rule

`internal/archtest` forbids `os/exec` in every core package (`internal/archtest/archtest_test.go:44-53`). `internal/task`, `internal/check` and `internal/workspace` are core. Only the packages in the `adapters` map may run processes (`internal/archtest/archtest_test.go:23-40`). Two ways stay inside the rule:

1. **Through the tmux runner** (no new package). `internal/task` already starts processes only through the `SessionRunner` port (`internal/task/ports.go:97-117`), implemented by `internal/session` (an adapter). A `hostd run-check --spec <file>` subcommand beside `run-agent` (`cmd/hostd/main.go:88-92`, `internal/session/launcher.go:18-76`) runs the command, and `Monitor` reads the exit code as it does for agents (`internal/task/monitor.go:115-186`). The user can watch it in the Terminal tab. `archtest_test.go` does not change.
2. **A new port and adapter**. A `CheckRunner` interface in `internal/task/ports.go`, implemented by a new adapter package (for example `internal/checkexec`) that uses `os/exec` with a timeout and an output cap, as `internal/gitexec` does for git. The new package must be added to `adapters` in `internal/archtest/archtest_test.go:23-40`: an existing test file changes, and that change must be named in the pull request.

Either way the core decides what to run, where and when; only the adapter runs it.

### Where it runs

- **Directory**: the task's work tree, `t.WorkingDir`, which is inside the worktree after launch (`internal/task/lifecycle.go:284-301`). A task with isolation `none` or `auto` without a worktree works in the main checkout, which the user may be editing too.
- **When**: on request from the phone, or at a lifecycle point (for example `Stop`, `internal/task/hooks.go:99-113`, or Mark done, `internal/task/lifecycle.go:430-437`). See decisions.
- **Agent running at the same time**: the agent can change files during the run. The fingerprint before and after the run (`internal/task/checks.go:139-157`, `Diffs.Fingerprint` in `internal/task/ports.go:160-167`) shows whether the result belongs to one work-tree state.

### Where it attaches

| Layer | Place | Change |
|---|---|---|
| Command source | `internal/config/config.go:89-97` (`RepositorySettings`) or a task field | where the command comes from (see decisions) |
| Run | `internal/task` new use case, beside `Lifecycle.Checks` (`internal/task/checks.go:236-286`) | build the run, call the runner, store the result, audit, publish `check.recorded` |
| Store | `internal/task/ports.go:87-94` (`CheckStore`), `internal/storage/sqlite/check_run_repo.go:19-36` | `InsertNew` works as is if `ref` is unique per run (for example `hostd:<uuid>`) |
| Migration | `migrations/0009_…sql` (or next free) | `ALTER TABLE check_runs ADD COLUMN source TEXT NOT NULL DEFAULT 'reported'` (`reported` \| `hostd`); the column comment in `0008` stays true for old rows |
| Domain | `internal/domain/check.go:7-23`, `internal/storage/sqlite/rows.go:223` | `Source` on `CheckRun` and on `checkRunRow`; the repository converts with `domain.CheckRun(c)` (`internal/storage/sqlite/check_run_repo.go:35`), so both change together |
| List | `internal/task/checks.go:251-258` | the newest-per-check key is `kind + check text`; a hostd run and a reported run of the same command would hide each other unless `source` joins the key |
| Retention | `internal/task/checks.go:128-130` | the 50-newest limit counts both sources unless split |
| Actions | `internal/task/actions.go:8-25` | a `run_check` button when a command is configured and the work tree exists |
| API | `internal/api/server.go:113`, `internal/api/handlers.go:245` | `POST /api/v1/tasks/{id}/checks/run` (or similar); `GET …/checks` rows gain `source` |

- **API fields**: a new POST route returning the run or `409` (no command, no work tree, a run already in progress); `source` on each check row; the task's `actions` gain `run_check`.
- **Web app**: the button comes from `actions` (`apps/mobile/web/app.js:292`); check rows (`apps/mobile/web/app.js:401-418`) mark hostd runs apart from reported ones; the Checks header text (`apps/mobile/web/app.js:294`) and the "recorded, not verified" comment (`apps/mobile/web/app.js:386`) need a second case.
- **Tests**: `internal/archtest` (stays green; changed only in option 2); `internal/session` (run-check spec, exit code, output cap) for option 1, or the new adapter's own tests for option 2; `internal/task` (`checks_test.go`: source, list key, retention, refusal without a work tree, one run at a time); `internal/api` (`checks_test.go`: new route, `source`, `actions`); `internal/storage/sqlite` (migration on an existing database); `internal/config` (if the command is a config key); `tests` E2E (a self-test step that runs a sandbox command and checks pass and fail); `tests/browser` (`task-sheet` or `new-task`: button and row label).
- **Docs**: `docs/security.md` (below), `docs/api.md` (Checks), `docs/architecture.md` (Check results `:251`, Layers and the dependency rule `:52`), `docs/install.md` (if a config key), `docs/testing.md`, `docs/project-roadmap.md`.

### Security effects for docs/security.md

hostd would run repository code on a request from the phone. What that changes:

1. **Code execution as the hostd user, outside the agent's guard.** `go test`, `npm test` and `make` run code from the work tree, which the agent wrote. That code runs without Claude's permission prompts or Codex's sandbox, with the user's files, keychain access and network. Today hostd runs no repository code (filter drivers, `core.fsmonitor` and `gpg.program` are blanked for this reason, `docs/security.md:63-70`).
2. **A phone token becomes a way to run code.** Today a token can type into an agent's terminal and approve its requests, but the agent still applies its own rules. A run button skips the agent. The command source then matters: a free-text command from the phone would break "no free-form shell" (`docs/security.md:56-57`); a command fixed in the host's config file limits the phone to "run this now".
3. **Secrets in the work tree.** `.worktreeinclude` copies files such as `.env` into the worktree (`internal/task/worktree.go:33-49`), so the check can read them, and its output can print them. The output tail goes through `security.Redact` and is cut, as for reported runs (`internal/task/checks.go:114-116`), with the same gap for unknown secret shapes (`docs/security.md:139-140`).
4. **Environment.** `run-agent` passes hostd's whole environment plus the hook token (`internal/session/launcher.go:36-40`, `internal/task/lifecycle.go:340`). A check must not get `PA_HOOK_TOKEN` (`internal/agent/hook.go:7`): with it, the checked code could post hook events and forge reported results.
5. **Resource limits.** A command that hangs, forks or fills the disk needs a timeout, a kill of the whole process group, an output cap and one run per task at a time. It also takes CPU from the running agents and from `max_concurrent` slots unless counted apart.
6. **Audit.** Each run needs an audit row with actor, task, command and exit code, like `task.reply` (`internal/task/lifecycle.go:667`).
7. **Trust level stays limited.** A hostd run proves the command passed against one work-tree state that the agent controls; it does not prove the tests themselves are meaningful.

## Decisions for the owner

Options are listed without a recommendation.

1. **A: values the API accepts.** (a) any string that passes a ref-like check (no leading `-`, no spaces), the CLI rejects the rest; (b) a list per provider from `Capabilities`; (c) a list in hostd's config file.
2. **A: Codex effort through the deprecated `-c`.** (a) use `-c model_reasoning_effort=…` as hooks already do; (b) offer effort for Claude only until Codex has a flag; (c) use `-p <profile>` files the user writes.
3. **A: on resume.** (a) keep the task's model and effort; (b) allow changing them at resume; (c) use the agent's default on resume.
4. **B: shape.** (a) one free text field; (b) a list of items stored as JSON, numbered in the prompt.
5. **B: editing after creation.** (a) fixed at creation, as title and description are; (b) editable, sent only to a new session; (c) editable and typed into a live session as a reply.
6. **B: what the agent is asked to do with them.** (a) only listed in the prompt; (b) the hand-off instruction (`internal/workspace/workspace.go:131`) also asks for met, not met or not checked per criterion.
7. **C: command source.** (a) per repository in hostd's config file (`workspace.repositories.<name>`); (b) per task, set at creation from the phone; (c) a fixed list in config, chosen per task.
8. **C: trigger.** (a) a phone button only; (b) automatically at `Stop` or Mark done; (c) both.
9. **C: runner.** (a) a tmux session through `SessionRunner` and a `run-check` subcommand; (b) a new adapter package with `os/exec`, which changes `internal/archtest/archtest_test.go`.
10. **C: without a worktree.** (a) refuse; (b) run in the main checkout with a warning.
11. **C: agent still running.** (a) allowed, with fingerprints before and after; (b) only while the task waits for input or has ended.
12. **C: network and sandbox.** (a) same rights as hostd; (b) a restricted environment (for example macOS `sandbox-exec`), not studied here.

## Not verified by running

- Every path and line above comes from reading the code at the commit named at the top.
- The CLI flags come from `--help` output only. No launch with `--model`, `--effort`, `-m` or `-c model_reasoning_effort` was run, with or without resume.
- The allowed values of Codex's `model_reasoning_effort`: not listed by its help.

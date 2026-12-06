# Task start point and worktree by default: the fetch was the attack surface

**Date**: 2026-12-05 22:30 – 2026-12-06 10:20
**Severity**: High (security finding, fixed before deploy)
**Component**: `workspace` (start point, fetch), task launch and create, config, `/api/v1/repositories`, new-task form
**Status**: Implemented and tested; deploy to launchd and the phone check on be-tix pending

## What Happened

New worktree tasks now start from freshly fetched `origin/master` instead of whatever the IDE has checked out, and isolation defaults to `worktree` (per-repo override in config). "Branch from" picks a branch, `origin/…` ref or commit. A failed fetch (no VPN) starts from the local ref with a `base_fetch` Inbox warning; a repo without the default ref starts from HEAD with `base_ref_missing`. Plan: `plans/261205-2228-task-start-point/`.

## The Brutal Truth

The feature took an evening; the fetch hardening took two review rounds. I treated `git fetch` like the existing read-only git calls and fixed only `core.sshCommand`. A fetch reads the shared repo config an agent can write, and git has many ways to run a program from it. My round-1 fix and the reviewer's own first recipe both missed `git://` + `core.gitProxy`, because `-c protocol.allow=never` loses to a repo's `protocol.<name>.allow`. Only `GIT_ALLOW_PROTOCOL` (env) wins over every protocol setting.

## Technical Details

- Programs a repo config could make hostd run during fetch, each now blocked and covered by a test that fails without the fix: `remote.origin.uploadpack` (forced `--upload-pack=git-upload-pack`), `ext::` and `git://`+`core.gitProxy` (`GIT_ALLOW_PROTOCOL=ssh:https:file`), `credential.helper`/`core.askPass` (blanked; verified against a TLS server returning 401), `core.sshCommand` (fixed `GIT_SSH_COMMAND`). Submodule fetch and auto maintenance off, hooks off.
- Silent staleness: with a narrow `remote.origin.fetch`, `git fetch origin master` succeeded without moving `origin/master`. Explicit refspec `+refs/heads/B:refs/remotes/R/B`, resolve by full name (a local branch called `origin/master` can no longer shadow it), `<remote>/HEAD` refused.
- Default `worktree` broke two self-test steps that silently relied on `auto`; the sandbox helper now asks for `auto` explicitly and the sandbox repo got a bare origin. The concurrency step kept passing while no longer testing `auto` — caught by reading, not by a failure.
- Web form preselected `worktree` for a plain directory, and the server refuses an explicit worktree outside git: a regression only the reviewer saw.
- Step 0 fetch from be-paylater with the launchd environment: connect timeout after 10 s (VPN off), so the fallback path is proven on the real host; SSH auth is not.

## What We Tried

- Round 1 hardening with `-c protocol.*` settings: closed `ext::`, left `git://`.
- Proved each security test fails with the hardening removed before trusting it (the first credential test could not fail; rewritten with a 401 TLS server).

## Root Cause Analysis

The codebase's invariant ("nothing the agent configures may run as hostd") was written for read-only calls. The first network-touching call needed a fresh threat model, not the existing reader plus one override.

## Lessons Learned

- For any git call that talks to a remote, start from `GIT_ALLOW_PROTOCOL`, a forced upload-pack, blank credential helpers and a fixed ssh command.
- A security test is only evidence once it has been seen failing.
- Changing a default needs a sweep of tests that depended on the old default even when they still pass.

## Next Steps

- Deploy to launchd when no task is running (asks the user first).
- Phone check on be-tix (main checkout on `feat/make-payment-outcome-metric`): default task diff shows only its own work; one "Branch from" task; one with VPN off showing the warning. Check SSH auth from launchd with VPN on.

# Security hardening: what the phone shows, who can reach hostd, and a smudge filter hiding behind includeIf

**Date**: 2026-12-06 11:38 – 12:58
**Severity**: High (S1 approval review, S3 code execution as hostd), Medium (S5 lockout and DNS rebinding)
**Component**: `approval`, `security` (tokens), `api` (Host check, auth, stream), `config`, `workspace` (worktree add/restore), web approval card and Inbox, self-test
**Status**: Implemented, reviewed, deployed 12:20 (loopback, ts.net and rebind checks passed); phone check by the user pending

## What Happened

Three findings from `plans/reports/security-assessment-261206-1108-hostd-security-report.md` were fixed (plan `plans/261206-1138-security-hardening-approval-host-smudge/`):
- **S1:** the phone showed 500 bytes of a command (120 in the Inbox) with whitespace collapsed, so a command whose tail sat behind 500 spaces was approvable. The whole target is now stored (up to 8,000 bytes) and shown with its spacing. Hidden characters appear as markers, and a target too long to store whole cannot be approved (409).
- **S5:** bad tokens from any local process locked the phone out, because every request through `tailscale serve` comes from 127.0.0.1. A website could do the same through DNS rebinding. Valid tokens are now never locked out, and a `Host` allow-list answers 421 to everything else.
- **S3:** the user chose to drop the 2026-12-03 smudge exception: no repository filter runs when a worktree is created or restored.

## The Brutal Truth

Blanking `filter.*.smudge` was a one-word regex change, and I called S3 done once the planted-filter test passed. The reviewer then got a smudge filter to run anyway. The driver was defined behind `includeIf.onbranch:agent/**` and `includeIf.gitdir:**/worktrees/**`. Both conditions are only true inside the new worktree, so `git config --get-regexp` run from the main checkout never listed it. My test planted the driver in the place where it was easy to find, not where an attacker would put it.

## Technical Details

- **Worktree creation:** worktrees are now created with `worktree add --no-checkout`, then checked out by `reset --hard --no-recurse-submodules` run *inside* the new worktree. Filter drivers are listed and blanked where the config actually applies. `--no-recurse-submodules` copies what `worktree add` does internally: without it, `submodule.recurse=true` in the repo config made `reset` fail on the submodule. The regression test covers both includeIf variants, with a plain-git control that does run the filter.
- **Lockout:**
  - The token is looked up first. A locked address only gets 429 for bad tokens, and a malformed one is refused without a DB lookup.
  - Failures are counted in a window one lockout period long, so a bad token a day no longer adds up to a lockout.
  - `*AuthError` carries an audit action only for the first failure of a window and for the lockout: 51 bad tokens write 2 rows.
- **Host check:**
  - Allowed: the loopback names, the bind address, the `app_url` host and the `allowed_origins` hosts, with the port ignored.
  - It runs as global gin middleware, so NoRoute static files, hooks and the WebSocket upgrade are covered.
  - The live `tailscale serve` traffic passed. The ts.net host is allowed through `app_url`, and loopback would be allowed too if serve rewrote the Host.
- **Hidden characters:**
  - The rule is `!unicode.IsGraphic` plus Zs other than the space, Other_Default_Ignorable_Code_Point, variation selectors, the braille blank and invalid UTF-8.
  - A literal `⟨` is shown as `⟨U+27E8⟩`, so a command cannot forge a marker.
  - The marker logic lives in Go (`approval.Visible`), where it is tested; the web only escapes the text, then highlights the markers.
- **409 rule (user decision, revised after review):** it counts the target only. Counting the whole tool input made a 9 KB Write unapprovable and a 7 KB one approvable, although the card shows neither file's content.
- **Tool input encoding:** it is now JSON-encoded without HTML escaping. Otherwise `&&` grows sixfold, and an ordinary chained command could have looked "cut".

## What We Tried

- First smudge fix: blank smudge in `newReader`. Passed my test; bypassed by includeIf (probe by the reviewer, reproduced by a failing test before the fix).
- First version of the "not reviewable" rule: counted the whole tool input (D2 as written), then narrowed it to the target.

## Root Cause Analysis

The "nothing the agent configures runs as hostd" invariant had been checked against config read from one place. Git config is not one place: includeIf makes it depend on the branch and the git dir. A command that switches into a new context (a new worktree, a new branch) has to be hardened in that context.

## Lessons Learned

- Probe a git hardening fix from the attacker's side: conditional includes, worktree-specific config and the branch the checkout lands on, not only `.git/config`.
- Before writing "the phone shows the whole request" in docs, check what the card actually renders. It renders the target, not the tool input.
- A lockout keyed by peer address is meaningless behind a local reverse proxy. Rely on token entropy, and keep the lockout for noise and audit volume only.

## Next Steps

- Phone check: a long or multi-line Bash command shows in full and offers only Review/Reject in the Inbox; a short one keeps quick Approve.
- Run `tests/real_codex_test.go` once to see whether Codex sends `tool_input.command` as an array. If so, the target falls back to JSON and newlines are not flagged.
- Open low items: runs of blank lines can push a tail out of view (the line count and risk high are shown), and the `failures` map is never pruned.
- Next security round: S6–S9 and govulncheck. S2 stays with the user (repo-b settings).

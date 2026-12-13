# Readable diff on the phone, and a count of which files get read

**Date**: 2026-12-13 21:45
**Severity**: Low
**Component**: `apps/mobile/web/app.js` (`patchToHtml`, `loadChanges`, `toggleFileDiff`), `apps/mobile/web/app.css`, `internal/task/diff.go`, `internal/api` (`taskDiff`, `Tasks` port)
**Status**: Committed on `feat/readable-diff`, not pushed, not checked on the iPhone yet. Plan: `plans/261213-2057-readable-diff-and-view-log/`

## What Happened

The task sheet's Changes section showed raw `git diff` text in an 11px box with its own scroll.
It now shows rows with one line-number column (new number for added and context lines, old number
for removed lines). Git's file header becomes short notes, and each hunk starts with
`⋯ line N · <function>`. The diff scrolls with the sheet, and the open file's row stays at the top
while you scroll. Lock and generated files are listed last and folded, and each diff ends with
"Next file". hostd now writes a `task.diff_view` audit row for each file diff it serves, so roadmap
#J (notes on diff lines) can be decided from data: ≥ 5 views per week and ≥ 2 replies naming a file
or line, over 14 days.

## The Brutal Truth

The first version only drew the line-number column correctly up to line 999. Its width was set
with an inline `style` attribute, and hostd's CSP (`style-src 'self'`) silently drops those. The
app already had the safe pattern (`data-w`, then set through CSSOM), and it was not used. The
browser spec missed this because its fixture had 24 lines. The code review found it.

## Technical Details

- hostd's patch for an untracked file starts with `new file (untracked)`, not git's
  `new file mode`. The first spec run caught this. The parser accepts both.
- Under `diff.suppressBlankEmpty=true`, which an agent can set in the repo's `.git/config`, git
  sends a blank context line as an empty string. Before the fix this shifted every number after
  it, for example `1,2,3` became `1,-,2`. Empty lines now count as context.
- The spec now has a 1,000-line pad and that setting on. Each of the two fixes was removed once to
  confirm the spec fails without it.
- Redaction turns a multi-line private key into a single `[REDACTED]` line, so the numbers after
  it are lower than git's. The user chose to document this rather than change `security.Redact`.

## What We Tried

Using the sheet as the scroll container for the sticky row works in WebKit (Playwright, iPhone 15
preset) and is not yet confirmed on the real phone.

## Root Cause Analysis

A browser rule (the CSP) was not part of the renderer's design. The spec's fixture was too small to
show where the code broke.

## Lessons Learned

Never put inline `style` in HTML strings in this app; set styles through CSSOM. Fixtures for
rendering code need edge cases such as large line numbers and blank context lines, not only the
common case.

## Next Steps

- Deploy, then on the iPhone at 390px: check the sticky row, line wrapping and "Next file"
  scrolling. Open one diff and confirm one `task.diff_view` row with `sqlite3` (read-only).
- 2026-12-27: run the #J query from the roadmap.
- Accepted: opening, closing and reopening a file while its diff is loading writes two audit rows.

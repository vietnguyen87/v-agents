import { execFileSync } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { test, expect, tab } from './helpers';

// calc.go at the task's base (1,000 comment lines at its end, so numbers pass 999), and
// after the "agent" edited it in three places.
const BASE = `package calc

import "fmt"

// Add returns a + b.
func Add(a, b int) int {
\treturn a + b
}

// Sub returns a - b.
func Sub(a, b int) int {
\treturn a - b
}

// Mul returns a * b.
func Mul(a, b int) int {
\treturn a * b
}

// Show prints a value.
func Show(v int) {
\tfmt.Println(v)
}
${Array.from({ length: 1000 }, (_, i) => `// pad ${i + 1}\n`).join('')}`;
const EDITED = BASE.replace('\treturn a + b\n', '\tsum := a + b\n\treturn sum\n').replace('fmt.Println(v)', 'fmt.Println("v =", v)')
  .replace('// pad 990\n', '// pad 990 edited\n');

// The numbers `git diff` gives these edits: added and context lines carry the new number,
// the removed line its old one.
const CALC_NUMBERS = ['4', '5', '6', '7', '7', '8', '9', '10', '11', '20', '21', '22', '22', '23', '24', '25', '26',
  '1011', '1012', '1013', '1013', '1014', '1015', '1016', '1017'];

const git = (dir: string, ...args: string[]) =>
  execFileSync('git', ['-C', dir, '-c', 'user.name=spec', '-c', 'user.email=spec@localhost', ...args]);

// The Changes section draws each file's patch as numbered rows without git's header, folds
// lock and generated files away, and steps from one file to the next. The mock agent edits
// nothing, so the spec edits the task's own repository (its directory, no worktree).
test('changes: readable diff, generated files folded, next file', async ({ app, host, sandbox }) => {
  const repo = join(dirname(sandbox.repo), `diff-${randomUUID().slice(0, 8)}`);
  mkdirSync(repo);
  writeFileSync(join(repo, 'calc.go'), BASE);
  git(repo, 'init', '-q');
  // Blank context lines then come without their leading space; they still count.
  git(repo, 'config', 'diff.suppressBlankEmpty', 'true');
  git(repo, 'add', 'calc.go');
  git(repo, 'commit', '-q', '-m', 'init');

  const title = `Changes ${randomUUID().slice(0, 8)}`;
  const res = await host.api.post('/api/v1/tasks', {
    data: { title, description: 'scenario:idle', provider: 'mock', category: 'testing', mode: 'interactive',
      working_dir: repo, isolation: 'none', start: true },
  });
  expect(res.ok(), await res.text()).toBeTruthy();
  const t = await res.json();
  host.created.push(t.id);
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT'); // started: the base commit is recorded

  writeFileSync(join(repo, 'calc.go'), EDITED);
  writeFileSync(join(repo, 'util.go'), 'package calc\n\nconst Name = "calc"'); // untracked, no final newline
  writeFileSync(join(repo, 'go.sum'), 'example.com/x v1.0.0 h1:abc=\n');

  await tab(app, 'work');
  await app.locator(`#taskList .card[data-task="${t.id}"]`).click();
  const changes = app.locator('#sheetContent #changes');
  await expect(changes).toContainText('3 files');

  // Generated files come last, folded under one row.
  const rows = changes.locator('.files > li');
  await expect(rows).toHaveCount(4);
  await expect(rows.nth(0)).toContainText('calc.go');
  await expect(rows.nth(1)).toContainText('util.go');
  await expect(rows.nth(2)).toContainText('Lock and generated files (1)');
  await expect(rows.nth(3)).toContainText('go.sum');
  await expect(rows.nth(3)).toBeHidden();

  // calc.go: three hunks, numbered like git, no header noise.
  const calc = rows.nth(0);
  await calc.locator('[data-act="difffile"]').click();
  const calcDiff = calc.locator('.output.diff');
  await expect(calcDiff.locator('.ln')).toHaveCount(CALC_NUMBERS.length);
  await expect(calcDiff.locator('.ln .no')).toHaveText(CALC_NUMBERS);
  await expect(calcDiff.locator('.ln.r .tx')).toHaveText(['return a + b', 'fmt.Println(v)', '// pad 990']); // whitespace-normalised
  await expect(calcDiff.locator('.hunk')).toHaveText(['⋯ line 4 · import "fmt"', '⋯ line 20 · func Mul(a, b int) int',
    '⋯ line 1011 · func Show(v int)']);
  // Four-digit numbers fit their column (its width is set through CSSOM: the CSP refuses inline styles).
  expect(await calcDiff.evaluate((e) => getComputedStyle(e).getPropertyValue('--nw').trim())).toBe('4ch');
  expect(await calcDiff.locator('.ln .no').evaluateAll((els) => els.filter((e) => e.scrollWidth > e.clientWidth + 1).length)).toBe(0);
  for (const noise of ['diff --git', 'index ', '+++', '--- a/']) await expect(calcDiff).not.toContainText(noise);
  await expect(calc.locator('[data-act="difffile"]')).toHaveCSS('position', 'sticky');
  // The redraw guard sees the open diff: a recorded check waits instead of redrawing.
  expect(await app.evaluate('checksBusy()')).toBe(true);

  // Next file: calc.go closes, util.go (a new file without a final newline) opens.
  await calc.locator('[data-act="nextfile"]').click();
  await expect(calc.locator('.patch')).toBeHidden();
  await expect(calc.locator('[data-act="difffile"]')).toHaveAttribute('aria-expanded', 'false');
  const util = rows.nth(1);
  const utilDiff = util.locator('.output.diff');
  await expect(utilDiff.locator('.ln .no')).toHaveText(['1', '2', '3']);
  await expect(utilDiff.locator('.fmeta')).toHaveText(['New file', 'No newline at end of file']);

  // The next file is in the folded group: it unfolds; the last file has no Next step.
  await util.locator('[data-act="nextfile"]').click();
  await expect(rows.nth(3)).toBeVisible();
  await expect(rows.nth(3).locator('.output.diff .ln .no')).toHaveText(['1']);
  await expect(rows.nth(3).locator('[data-act="nextfile"]')).toHaveCount(0);

  // Folding the group closes its diff; with nothing open the guard lets redraws through.
  await rows.nth(2).locator('[data-act="genfiles"]').click();
  await expect(rows.nth(3)).toBeHidden();
  expect(await app.evaluate('checksBusy()')).toBe(false);
});

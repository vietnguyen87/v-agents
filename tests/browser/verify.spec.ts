import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { test, expect, tab } from './helpers';

// hostd runs the repository's configured verify command itself when "Run check" is tapped; the
// button stays disabled while it runs, and the result arrives as a check.recorded event and
// shows as a row run by hostd, without a reload.
test('run check: a passing hostd run appears without a reload', async ({ app, host }) => {
  const t = await host.createRepoTask('idle');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  const detail = await host.task(t.id);
  expect(detail.actions!.map((a) => a.id)).toEqual(['complete', 'verify', 'cancel', 'open_terminal']);

  await tab(app, 'work');
  await app.locator(`#taskList .card[data-task="${t.id}"]`).click();
  const run = app.locator('#sheetContent .actions button[data-act="verify"]');
  await expect(run).toHaveText('Run check');
  await expect(app.locator('#checks')).toContainText('No check result recorded');

  await run.click();
  await expect(run).toHaveText('Check running…');
  await expect(run).toBeDisabled();
  const row = app.locator('#checks li').filter({ hasText: 'run by hostd' });
  await expect(row).toHaveCount(1);
  await expect(row.locator('.cst')).toHaveText('✓');
  await expect(row.locator('.cname')).toContainText('echo verified');
  await expect(run).toHaveText('Run check');
  await expect(run).toBeEnabled();

  // A run started elsewhere while the sheet still offers the button: hostd's 409 shows as its
  // own message, not a generic error.
  // Other workers' events toast too, so every toast is recorded rather than read once.
  await app.evaluate(() => {
    const el = document.querySelector('#toast')!, seen: string[] = [];
    (window as unknown as { toasts: string[] }).toasts = seen;
    new MutationObserver(() => seen.push(`${el.className}|${el.textContent}`))
      .observe(el, { attributes: true, childList: true, characterData: true, subtree: true });
  });
  const res = await host.api.post(`/api/v1/tasks/${t.id}/verify`);
  expect(res.status()).toBe(202);
  await run.click();
  await expect.poll(() => app.evaluate(() => (window as unknown as { toasts: string[] }).toasts))
    .toContainEqual(expect.stringMatching(/\berror\b.*\|.*a verify run is in progress for this task; try again when it ends/));
  await host.waitVerifyIdle(t.id);
  await expect(run).toHaveText('Run check');
  await expect(run).toBeEnabled();
});

// A failing hostd run shows its exit code and output tail like an agent's failure, with no
// Open Terminal (it ran in no session); the agent's own failure keeps its Open Terminal.
test('run check: a failing hostd run shows its output tail', async ({ app, host }) => {
  const t = await host.createRepoTask('checks');
  const done = await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  expect(done.worktree_path).toBeTruthy();
  writeFileSync(join(done.worktree_path!, 'FAIL'), 'lint: 2 problems in calc.go\n');

  await tab(app, 'work');
  await app.locator(`#taskList .card[data-task="${t.id}"]`).click();
  const agentFail = app.locator('#checks li').filter({ hasText: 'go build ./...' });
  await expect(agentFail).toContainText('reported by agent');

  await app.locator('#sheetContent .actions button[data-act="verify"]').click();
  const row = app.locator('#checks li').filter({ hasText: 'run by hostd' });
  await expect(row.locator('.cst')).toHaveText('✗');
  await expect(row).toContainText('exit 3');
  await row.locator('button.checkrow').click();
  await expect(row.locator('.checktail .output')).toHaveText('lint: 2 problems in calc.go');
  await expect(row.locator('.checktail')).toBeVisible();
  await expect(row.getByRole('button', { name: 'Open Terminal' })).toHaveCount(0);

  await agentFail.locator('button.checkrow').click();
  await expect(agentFail.locator('.checktail .output')).toContainText('undefined: foo');
  await expect(agentFail.getByRole('button', { name: 'Open Terminal' })).toHaveCount(1);
});

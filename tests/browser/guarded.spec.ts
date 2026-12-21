import { test, expect, tab } from './helpers';

test('task sheet flags guarded changes and stays quiet at zero', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  let guarded = true;
  await app.route(`**/api/v1/tasks/${t.id}/diff`, (route) => route.fulfill({ json: {
    base: 'abcdef12', guarded_count: guarded ? 1 : 0,
    files: [
      { path: 'scripts/gate.sh', status: 'modified', guarded, additions: 1, deletions: 1 },
      { path: 'new_test.go', status: 'added', additions: 5, deletions: 0 },
    ],
  } }));
  await tab(app, 'work');
  const card = app.locator(`#taskList .card[data-task="${t.id}"]`);
  await card.click();
  await expect(app.locator('#guardedSummary')).toHaveText('1 guarded file changed');
  await expect(app.locator('#guardedSummary + h3')).toHaveText('Changes');
  await expect(app.locator('#changes .filebtn').filter({ hasText: 'Guarded' })).toHaveCount(1);
  await expect(app.locator('[data-path="scripts/gate.sh"]')).toContainText('Guarded');

  await app.locator('#sheetClose').click();
  guarded = false;
  await card.click();
  await expect(app.locator('#changes')).toContainText('2 files');
  await expect(app.locator('#guardedSummary')).toBeHidden();
  await expect(app.locator('#changes')).not.toContainText('Guarded');
});

test('task sheet marks removed lines strongly and additions-only lightly', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  await app.route(`**/api/v1/tasks/${t.id}/diff`, (route) => route.fulfill({ json: {
    base: 'abcdef12', guarded_count: 2, guarded_removed_count: 1,
    files: [
      { path: 'a_test.go', status: 'modified', guarded: true, guarded_kind: 'removed', additions: 1, deletions: 2 },
      { path: 'b_test.go', status: 'modified', guarded: true, guarded_kind: 'added_only', additions: 4, deletions: 0 },
    ],
  } }));
  await tab(app, 'work');
  await app.locator(`#taskList .card[data-task="${t.id}"]`).click();
  await expect(app.locator('#guardedSummary')).toHaveText('2 guarded files changed, 1 with removed lines');
  const strong = app.locator('[data-path="a_test.go"] strong.warn');
  await expect(strong).toHaveText('Guarded');
  const light = app.locator('[data-path="b_test.go"] .warn-soft');
  await expect(light).toHaveText('Guarded');
  await expect(app.locator('[data-path="b_test.go"] strong')).toHaveCount(0);
});

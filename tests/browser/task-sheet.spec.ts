import { test, expect, tab } from './helpers';

// The task sheet draws the buttons hostd sends, in its order, and a reply box only when it
// says a reply can be sent; after Mark done the ended task offers resume and archive.
test('task sheet buttons come from the host', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  const detail = await host.task(t.id);
  expect(detail.can_reply).toBe(true);
  expect(detail.actions!.map((a) => a.id)).toEqual(['complete', 'cancel', 'open_terminal']);

  await tab(app, 'work');
  await app.locator(`#taskList .card[data-task="${t.id}"]`).click();
  const acts = app.locator('#sheetContent .actions button');
  await expect(acts).toHaveText(['Mark done', 'Cancel', 'Open terminal']);
  await expect(app.locator(`#sheetContent form[data-reply="${t.id}"]`)).toBeVisible();

  app.once('dialog', (d) => d.accept());
  await acts.filter({ hasText: 'Mark done' }).click();
  await host.waitStatus(t.id, 'COMPLETED');
  await expect(acts.first()).toHaveText(/Resume session|Restart/);
  await expect(acts.filter({ hasText: 'Archive' })).toHaveCount(1);
  await expect(acts.filter({ hasText: 'Cancel' })).toHaveCount(0);
  await expect(app.locator(`#sheetContent form[data-reply="${t.id}"]`)).toHaveCount(0);
});

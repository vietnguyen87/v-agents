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

// A task list redraw (an event or the Work tab loading the list) that lands between the press
// and the release of a tap must not swallow it: the sheet still opens. The list is cut to this
// spec's task, so other workers' tasks do not move its card between the measure and the press.
test('a tap on a task card survives a list redraw mid-tap', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  await app.route('**/api/v1/tasks?active=1', async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    body.tasks = body.tasks.filter((x: { id: string }) => x.id === t.id);
    await route.fulfill({ response: res, json: body });
  });
  await tab(app, 'work');
  const card = app.locator(`#taskList .card[data-task="${t.id}"]`);
  await expect(app.locator('#taskList .card')).toHaveCount(1);
  let box: { x: number; y: number; width: number; height: number } | null = null;
  await expect.poll(async () => (box = await card.boundingBox())).not.toBeNull(); // null while a redraw replaces it
  await app.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
  await app.mouse.down();
  await app.evaluate(() => (window as unknown as { renderTasks: () => void }).renderTasks());
  await app.mouse.up();
  await expect(app.locator('#sheet')).toBeVisible();
  await expect(app.locator('#sheetTitle')).toHaveText(t.title);
});

// Acceptance criteria (sent through the API) are shown in a folded block of the sheet as
// text: a criterion holding HTML is shown, never run.
test('task sheet shows acceptance criteria escaped in a folded block', async ({ app, host }) => {
  const html = '<img src=x onerror="window.__criteriaXSS=1"><b>bold</b>';
  const t = await host.createTask('idle', 'interactive', { acceptance_criteria: ['  Tests pass  ', html] });
  expect(t.acceptance_criteria).toEqual(['Tests pass', html]);
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');

  await tab(app, 'work');
  await app.locator(`#taskList .card[data-task="${t.id}"]`).click();
  const block = app.locator('#sheetContent details.criteria');
  await expect(block).toBeVisible();
  await expect(block).not.toHaveAttribute('open', '');
  await expect(block.locator('summary')).toHaveText('Acceptance criteria (2)');
  await block.locator('summary').click();
  await expect(block.locator('li')).toHaveText(['Tests pass', html]);
  await expect(block.locator('img, b')).toHaveCount(0);
  expect(await app.evaluate(() => (window as any).__criteriaXSS)).toBeUndefined();
});

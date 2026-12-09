import { test, expect, tab } from './helpers';

// An approval is answered from its Inbox item; afterwards the item is history (says how it
// ended, grey bar, out of the Approvals filter), and opening the task reads all its items.
test('approve from the Inbox, item becomes history, opening the task reads its items', async ({ app, host }) => {
  const t = await host.createTask('approve', 'headless');
  await host.waitStatus(t.id, 'WAITING_FOR_APPROVAL');

  await tab(app, 'inbox');
  const approveBtn = app.locator(`#inboxList .note[data-for="${t.id}"] [data-nact="approve"]`);
  await expect(approveBtn).toBeVisible();
  const noteId = await approveBtn.getAttribute('data-note');
  const item = app.locator(`#inboxList .note[data-note="${noteId}"]`);
  await expect(item).toContainText('rm -rf ./build'); // the whole command, before it is approved
  await expect(item.locator('.meta').first()).toContainText('Needs approval');

  await approveBtn.click();
  const done = await host.waitStatus(t.id, 'COMPLETED');
  expect(await host.sessionOutput(done.session_id!)).toContain('permission granted');

  // Answered: history, not a request.
  await expect(item.locator('.meta').first()).toContainText('Approved');
  await expect(item.locator('.sev')).toHaveClass(/closed/);
  await expect(item.locator('[data-nact="approve"], [data-nact="reject"]')).toHaveCount(0);
  await app.locator('#inboxFilter button[data-f="approvals"]').click();
  await expect(app.locator('#inboxFilter button[data-f="approvals"]')).toHaveClass(/on/);
  await expect(app.locator(`#inboxList .note[data-for="${t.id}"]`)).toHaveCount(0);
  await app.locator('#inboxFilter button[data-f="all"]').click();

  // The task ended with an item still unread (its completion); opening the task reads it.
  const unread = async () => (await host.task(t.id)).notifications.filter((n) => !n.read_at).length;
  await expect.poll(unread).toBeGreaterThan(0);
  await tab(app, 'work');
  await app.locator('#taskFilter button[data-f="all"]').click();
  await app.locator(`#taskList [data-task="${t.id}"]`).click();
  await expect(app.locator('#sheet')).toBeVisible();
  await expect(app.locator('#sheetContent .status')).toHaveText('Done');
  await expect.poll(unread).toBe(0);
  await app.locator('#sheetClose').click();
  await tab(app, 'inbox');
  await expect(app.locator(`#inboxList .note[data-for="${t.id}"]`).first()).toBeVisible();
  await expect(app.locator(`#inboxList .note.unread[data-for="${t.id}"]`)).toHaveCount(0);
});

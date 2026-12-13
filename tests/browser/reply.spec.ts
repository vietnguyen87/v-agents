import { test, expect, tab } from './helpers';

// A task waiting for input shows the agent's last reply in its Inbox item with a reply box;
// a quick reply reaches the agent, whose next reply shows up in the Inbox.
test('reply to a waiting agent from the Inbox', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');

  await tab(app, 'inbox');
  const form = app.locator(`#inboxList form[data-reply="${t.id}"]`);
  await expect(form).toBeVisible();
  const item = app.locator(`#inboxList .note[data-for="${t.id}"]`).filter({ has: app.locator(`form[data-reply="${t.id}"]`) });
  await expect(item.locator('.lastmsg')).toContainText('Should I continue with the cleanup?');

  await form.locator('[data-chip="Continue"]').click();
  await expect(form.locator('input[name="text"]')).toHaveValue('Continue');
  await form.locator('button[type="submit"]').click();

  // The agent got the line and ended its next turn with it.
  await expect(app.locator(`#inboxList .note[data-for="${t.id}"] .lastmsg`).first()).toContainText('Received: Continue');
  const { task } = await host.task(t.id);
  expect(await host.sessionOutput(task.session_id!)).toContain('received: Continue');

  // The answered question folds into the newest reply's card instead of keeping its own.
  const card = app.locator(`#inboxList .note[data-for="${t.id}"]`).filter({ has: app.locator('[data-earlier]') });
  await expect(app.locator(`#inboxList .note[data-for="${t.id}"] .body > .lastmsg`)).toHaveCount(1);
  const toggle = card.locator('[data-earlier]');
  await expect(toggle).toHaveText('▸ 1 earlier reply');
  await expect(card.locator('.earlier')).toBeHidden();
  await toggle.click();
  await expect(card.locator('.earlier')).toContainText('Should I continue with the cleanup?');
  await expect(toggle).toHaveText('▾ 1 earlier reply');
});

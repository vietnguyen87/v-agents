import { test, expect, tab } from './helpers';

// The Terminal tab gets the screen pushed over a WebSocket: no polling of /output while the
// stream is open, and what the user types shows up without asking for it.
test('terminal shows the session live from the stream, without polling', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  const { task } = await host.task(t.id);

  const polled: string[] = [];
  app.on('request', (r) => { if (/\/sessions\/[^/]+\/output/.test(r.url())) polled.push(r.url()); });

  await tab(app, 'terminal');
  // The picker sits behind "Switch session" (shown when there is more than one).
  if (await app.locator('#switchBtn').isVisible()) {
    await app.locator('#switchBtn').click();
    await app.locator('#sessionPick').selectOption(task.session_id!);
  }
  await expect(app.locator('#termStatus')).toContainText('Live');
  await expect(app.locator('#termName')).toHaveText(task.title);

  // One row of main keys; the rare ones and SSH attach sit behind More.
  await expect(app.locator('#keys > button[data-k]')).toHaveCount(6);
  await expect(app.locator('#moreKeys')).toBeHidden();
  await app.locator('#moreKeysBtn').click();
  await expect(app.locator('#moreKeys button[data-k="C-b"]')).toBeVisible();
  await expect(app.locator('#sshBtn')).toBeVisible();
  if (process.env.TERM_SHOT) await app.screenshot({ path: process.env.TERM_SHOT + '-more.png' });
  await app.locator('#moreKeysBtn').click();
  await expect(app.locator('#moreKeys')).toBeHidden();
  await expect(app.locator('#term')).toContainText('turn finished');

  await app.locator('#termInput').fill('hello');
  await app.locator('#termForm button').click();
  await expect(app.locator('#term')).toContainText('received: hello');

  if (process.env.TERM_SHOT) await app.screenshot({ path: process.env.TERM_SHOT + '.png' });
  expect(polled).toEqual([]);
});

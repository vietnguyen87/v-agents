import { test, expect, tab } from './helpers';

// The Terminal tab gets the screen pushed over a WebSocket: no polling of /output while the
// stream is open, and what the user types shows up without asking for it.
test('terminal shows the session live from the stream, without polling', async ({ app, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  const { task } = await host.task(t.id);

  const polled: string[] = [];
  const listed: string[] = [];
  app.on('request', (r) => {
    if (/\/sessions\/[^/]+\/output/.test(r.url())) polled.push(r.url());
    if (/\/api\/v1\/(sessions|tasks)(\?|$)/.test(r.url())) listed.push(new URL(r.url()).pathname + new URL(r.url()).search);
  });

  await tab(app, 'terminal');
  // The picker sits behind "Switch session" (shown when there is more than one).
  if (await app.locator('#switchBtn').isVisible()) {
    await app.locator('#switchBtn').click();
    await app.locator('#sessionPick').selectOption(task.session_id!);
  }
  await expect(app.locator('#termStatus')).toContainText('Live');
  await expect(app.locator('#termName')).toHaveText(task.title);
  // The header names the task, its repository and its status from one sessions request.
  await expect(app.locator('#termRepo')).toHaveText(`· ${task.repo_name}`);
  await expect(app.locator('#termTask .status')).toHaveText('Needs reply');
  // Other specs' agents starting reload the list, so count only the kind of request.
  const sessionLoads = listed.filter((u) => u.startsWith('/api/v1/sessions'));
  expect(sessionLoads.length).toBeGreaterThan(0);
  expect(sessionLoads.filter((u) => u !== '/api/v1/sessions?with_task=1')).toEqual([]);
  expect(listed.filter((u) => u.startsWith('/api/v1/tasks?archived'))).toEqual([]);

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

import { test, expect, tab } from './helpers';

// When hostd is stopped behind a proxy (tailscale serve), the proxy itself answers 502/503/504
// with no JSON body. The app says hostd is not responding instead of a bare "HTTP 502", and
// keeps hostd's own error text when hostd answers with an {error}.
const TASK_LIST = /\/api\/v1\/tasks(\?|$)/;

test('a proxy 502 on the task list says hostd is not responding', async ({ app }) => {
  await app.route(TASK_LIST, (route) => route.fulfill({ status: 502, contentType: 'text/plain', body: 'Bad Gateway' }));
  await tab(app, 'inbox');
  await tab(app, 'work');
  await expect(app.locator('#taskList')).toContainText('hostd is not responding (HTTP 502 from the proxy in front of it)');
});

test("hostd's own 503 keeps its error text", async ({ app }) => {
  await app.route(TASK_LIST, (route) => route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'task store unavailable' }) }));
  await tab(app, 'inbox');
  await tab(app, 'work');
  await expect(app.locator('#taskList')).toContainText('task store unavailable');
  await expect(app.locator('#taskList')).not.toContainText('hostd is not responding');
});

test('a dropped event stream with /health at 502 says hostd is not responding in the top bar', async ({ page, sandbox }) => {
  // The first stream connection passes through; once it is dropped, every later one is
  // refused and /health answers as a proxy does while hostd is down.
  let connections = 0;
  const first: { close?: () => Promise<void> } = {};
  await page.routeWebSocket(/\/api\/v1\/events\/stream$/, (ws) => {
    if (++connections === 1) {
      const server = ws.connectToServer();
      server.onMessage((m) => ws.send(m));
      first.close = () => ws.close();
    } else {
      ws.close();
    }
  });
  await page.goto(`${sandbox.url}/#token=${encodeURIComponent(sandbox.token)}`);
  await expect(page.locator('#connDot')).toHaveClass(/dot-on/);

  await page.route(/\/health$/, (route) => route.fulfill({ status: 502, contentType: 'text/plain', body: 'Bad Gateway' }));
  await first.close!();
  await expect(page.locator('#connDot')).toHaveClass(/dot-off/);
  await expect(page.locator('#profileName')).toContainText('hostd not responding');
});

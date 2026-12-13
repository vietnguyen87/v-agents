import { test, expect, tab } from './helpers';
import type { Page } from '@playwright/test';

// After a deploy (or a rollback) the event stream's hello reports another hostd version and
// the running app reloads itself, so app.js always matches the API it talks to. The route
// passes the stream through and rewrites hello's version from the second connection on.
async function bumpVersionOnReconnect(page: Page) {
  let connections = 0;
  const conns: { close: () => Promise<void> }[] = [];
  await page.routeWebSocket(/\/api\/v1\/events\/stream$/, (ws) => {
    const n = ++connections;
    const server = ws.connectToServer();
    server.onMessage((m) => {
      if (n > 1 && typeof m === 'string') {
        const msg = JSON.parse(m);
        if (msg.type === 'hello') { msg.version = 'v-next'; m = JSON.stringify(msg); }
      }
      ws.send(m);
    });
    conns.push({ close: () => ws.close() });
  });
  // dropFirst closes the first connection; the app reconnects within its 1 s backoff.
  return { dropFirst: async () => { await expect.poll(() => conns.length).toBeGreaterThan(0); await conns[0].close(); } };
}

async function openApp(page: Page, url: string, token: string) {
  await page.goto(`${url}/#token=${encodeURIComponent(token)}`);
  await expect(page.locator('#connDot')).toHaveClass(/dot-on/);
  await page.evaluate(() => { (window as unknown as { beforeReload: boolean }).beforeReload = true; });
}
const stillSamePage = (page: Page) => page.evaluate(() => !!(window as unknown as { beforeReload?: boolean }).beforeReload);

test('a new hostd version reloads the idle app once', async ({ page, sandbox }) => {
  const route = await bumpVersionOnReconnect(page);
  await openApp(page, sandbox.url, sandbox.token);
  const reloaded = page.waitForEvent('load');
  await route.dropFirst();
  await reloaded;
  await expect(page.locator('#connDot')).toHaveClass(/dot-on/);
  expect(await stillSamePage(page)).toBe(false);
  await expect(page.locator('#reloadBanner')).toHaveCount(0);
});

test('a new hostd version with unsent text shows a banner and reloads only on tap', async ({ page, sandbox }) => {
  const route = await bumpVersionOnReconnect(page);
  await openApp(page, sandbox.url, sandbox.token);
  await tab(page, 'chat');
  // Typed, then left: on a phone a tap elsewhere leaves nothing focused.
  await page.locator('#chatInput').fill('half-typed question');
  await page.locator('#chatInput').blur();
  await route.dropFirst();
  await expect(page.locator('#reloadBanner')).toBeVisible();
  expect(await stillSamePage(page)).toBe(true);
  const reloaded = page.waitForEvent('load');
  await page.locator('#reloadBanner').click();
  await reloaded;
  expect(await stillSamePage(page)).toBe(false);
});

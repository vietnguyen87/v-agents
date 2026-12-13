import { test, expect } from './helpers';
import type { Page, Request } from '@playwright/test';

// What one alert round costs: open the app from an alert link, read the card, reply, and
// see the agent's next reply. Counted from the page's own requests (headers included).
function meter(page: Page) {
  const reqs: Request[] = [];
  page.on('requestfinished', (r) => reqs.push(r));
  return {
    inboxLoads: () => reqs.filter((r) => new URL(r.url()).pathname === '/api/v1/inbox').length,
    async report() {
      let bytes = 0;
      for (const r of reqs) {
        const s = await r.sizes();
        bytes += s.requestHeadersSize + s.requestBodySize + s.responseHeadersSize + s.responseBodySize;
      }
      return { requests: reqs.length, bytes };
    },
  };
}

test('an alert round loads the Inbox a few times and stays within the data budget', async ({ page, sandbox, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');

  const m = meter(page);
  await page.goto(`${sandbox.url}/#token=${encodeURIComponent(sandbox.token)}&tab=inbox&task=${t.id}`);
  const form = page.locator(`#inboxList form[data-reply="${t.id}"]`);
  await expect(form).toBeVisible();
  const card = page.locator(`#inboxList .note.focus[data-for="${t.id}"]`);
  await card.locator('.msgtext').click(); // read
  await expect(card).not.toHaveClass(/unread/);
  await form.locator('input[name="text"]').fill('Continue');
  await form.locator('button[type="submit"]').click();
  await expect(page.locator(`#inboxList .note[data-for="${t.id}"] .lastmsg`).first()).toContainText('Received: Continue');

  const { requests, bytes } = await m.report();
  console.log(`alert round: ${requests} requests, ${(bytes / 1024).toFixed(1)} KB, ${m.inboxLoads()} Inbox loads`);
  // Quiet, a round is 2 loads (before: ~5). The sandbox is shared with specs running in
  // parallel, whose events also reload the Inbox, so the limit leaves room for those.
  expect(m.inboxLoads()).toBeLessThanOrEqual(4);
  // Budget for a round on 4G; this one starts cold (no cached web files), a phone revalidates them (304).
  expect(bytes).toBeLessThan(80 * 1024);
});

// On a slow link the first load and the replayed events overlap: the replay must not cause
// a second load of the same list, and an older answer must never replace a newer one.
test('a slow Inbox at boot is loaded once and not overwritten', async ({ page, sandbox, host }) => {
  const t = await host.createTask('idle', 'interactive');
  await host.waitStatus(t.id, 'WAITING_FOR_INPUT');
  await page.route('**/api/v1/inbox?*', async (route) => {
    await new Promise((r) => setTimeout(r, 800));
    await route.continue();
  });
  const m = meter(page);
  await page.goto(`${sandbox.url}/#token=${encodeURIComponent(sandbox.token)}&tab=inbox`);
  await expect(page.locator(`#inboxList form[data-reply="${t.id}"]`)).toBeVisible();
  await page.waitForTimeout(1500); // any extra load the replay would cause has finished
  expect(m.inboxLoads()).toBeLessThanOrEqual(2);
  await expect(page.locator(`#inboxList form[data-reply="${t.id}"]`)).toBeVisible();
});

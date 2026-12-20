import { test, expect, tab } from './helpers';

// The Resources tab draws one card per installed agent from GET /usage/agents. In the sandbox
// that is the mock agent (Claude Code and Codex too when the machine has them). A headless
// mock run reports a fixed reading: output on mock-1, a 5h window with 88% left and a weekly
// window whose reset has passed. Other specs' headless runs add to the totals, so only the
// shape is checked here, not the sums.
test('agent card: limits, stale window, tiles, details and the period switch', async ({ app, host }) => {
  const t = await host.createTask('quick', 'headless');
  await host.waitStatus(t.id, 'COMPLETED');
  await expect.poll(async () => (await host.task(t.id) as unknown as { usage: unknown[] }).usage.length).toBeGreaterThan(0);

  await tab(app, 'resources');
  const card = app.locator('#agentCards section[data-agent="mock"]');
  await expect(card.locator('h2')).toHaveText('Mock');
  // The cards come before the host card.
  const order = await app.locator('#view-resources > *').evaluateAll((els) => els.map((e) => e.id));
  expect(order.indexOf('agentCards')).toBeLessThan(order.indexOf('hostCard'));

  const rows = card.locator('.limit-row');
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toContainText('5h');
  await expect(rows.nth(0)).toContainText('88% left');
  await expect(rows.nth(0)).toContainText(/Resets (\w{3} \d\d\/\d\d )?\d\d:\d\d · in 2h 1\dm/);
  await expect(rows.nth(0).locator('[role="meter"]')).toHaveAttribute('aria-valuenow', '88');
  // A reading past its reset shows the reset, never a percentage.
  await expect(rows.nth(1)).toContainText('Week');
  await expect(rows.nth(1)).toContainText('no reading since reset');
  await expect(rows.nth(1)).not.toContainText('% left');
  await expect(card).toContainText(/As of \d\d:\d\d/);

  await expect(card.locator('.tile .lbl')).toHaveText(['Output', 'Input, uncached', 'Cache hit']);
  await expect(card.locator('.tile .num').first()).toHaveText(/^\d+(\.\d)?[KM]?$/);

  // Details: output by model and the top tasks; a top task opens its sheet.
  const more = card.locator('button.details-toggle');
  await expect(more).toContainText('mock-1');
  await more.click();
  await expect(more).toHaveAttribute('aria-expanded', 'true');
  await expect(card.locator('.legend')).toContainText('mock-1');
  const top = card.locator('button[data-open-task]');
  await expect(top.first()).toBeVisible();
  const id = await top.first().getAttribute('data-open-task');
  await top.first().click();
  await expect(app.locator('#sheet')).toBeVisible();
  await expect(app.locator('#sheetContent')).toContainText(id!.slice(0, 8));
  await app.locator('#sheetClose').click();

  // The period switch reloads the cards with the period asked for, and is remembered.
  const req = app.waitForRequest((r) => r.url().includes('/api/v1/usage/agents?period=7d'));
  await app.locator('#agentPeriod button[data-p="7d"]').click();
  await req;
  await expect(app.locator('#agentPeriod button[data-p="7d"]')).toHaveAttribute('aria-pressed', 'true');
  await app.reload();
  await tab(app, 'resources');
  await expect(app.locator('#agentPeriod button[data-p="7d"]')).toHaveAttribute('aria-pressed', 'true');
});

// The app draws whatever agents the host lists, names included: here a Claude card with no
// limits and no usage today, and a Codex card low on both windows. Nothing is invented: no
// limit section without a reading, and an empty period offers the next one.
test('agent cards: empty period, no limits, low windows', async ({ app }) => {
  const now = Date.now();
  const iso = (ms: number) => new Date(now + ms).toISOString();
  const zero = { tasks: 0, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0,
    cache_hit_percent: null, reported_cost_usd: null, cost_complete: false };
  await app.route('**/api/v1/usage/agents?*', (route) => route.fulfill({ json: {
    period: 'today', since: iso(-3600_000),
    agents: [
      { provider: 'claude', version: '2.1.334', running_tasks: 2, limits: [], totals: zero, by_model: [], top_tasks: [] },
      { provider: 'codex', version: '0.177.3', running_tasks: 0,
        limits: [
          { window: 'primary', window_minutes: 300, used_percent: 94, resets_at: iso(3600_000), observed_at: iso(-60_000), stale: false },
          { window: 'secondary', window_minutes: 10080, used_percent: 73, resets_at: iso(3 * 86400_000), observed_at: iso(-60_000), stale: false },
          // Not stale when the host answered, but its reset has passed by the time it is drawn
          // (a phone left asleep); no window length reported.
          { window: 'extra', window_minutes: 0, used_percent: 50, resets_at: iso(-60_000), observed_at: iso(-120_000), stale: false },
        ],
        totals: { ...zero, tasks: 1, input_tokens: 900, output_tokens: 1250000, cache_read_tokens: 9100, cache_hit_percent: 91 },
        by_model: [{ model: 'gpt-6.3-astra', output_tokens: 1250000, tasks: 1 }],
        top_tasks: [{ task_id: 'aaaaaaaa-0000-0000-0000-000000000000', title: '<b>not markup</b>', output_tokens: 1250000 }] },
    ],
  } }));
  await tab(app, 'resources');
  const claude = app.locator('#agentCards section[data-agent="claude"]');
  const codex = app.locator('#agentCards section[data-agent="codex"]');
  await expect(claude.locator('h2')).toHaveText('Claude');
  await expect(claude).toContainText('2 active');
  await expect(claude.locator('.limit-row')).toHaveCount(0);
  await expect(claude).toContainText('No Claude sessions today.');
  await expect(claude.locator('.tile')).toHaveCount(0);
  await expect(claude.locator('button[data-period="7d"]')).toHaveText('Show 7 days');

  await expect(codex).toContainText('idle');
  await expect(codex.locator('.limit-row').nth(0)).toContainText('6% left');
  await expect(codex.locator('.limit-row').nth(0).locator('.bar > i')).toHaveClass(/hot/);
  await expect(codex.locator('.limit-row').nth(1)).toContainText('27% left');
  await expect(codex.locator('.limit-row').nth(1).locator('.bar > i')).toHaveClass(/warn/);
  await expect(codex.locator('.limit-row').nth(2)).toContainText('extra');
  await expect(codex.locator('.limit-row').nth(2)).toContainText('no reading since reset');
  await expect(codex.locator('.limit-row').nth(2)).not.toContainText('% left');
  await expect(codex.locator('.tile .num')).toHaveText(['1.3M', '900', '91%']);
  await codex.locator('button.details-toggle').click();
  await expect(codex.locator('button[data-open-task]')).toContainText('<b>not markup</b>');
});

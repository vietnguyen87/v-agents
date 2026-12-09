import { test, expect } from './helpers';

test('a #token= link connects without the profile sheet and leaves no token in the URL', async ({ page, sandbox }) => {
  await page.goto(`${sandbox.url}/#token=${encodeURIComponent(sandbox.token)}`);
  await expect(page.locator('#connDot')).toHaveClass(/dot-on/);
  await expect(page.locator('#sheet')).toBeHidden();
  expect(new URL(page.url()).hash).toBe('');
  await expect(page.locator('#view-work')).toHaveClass(/active/);
});

test('without a token the profile sheet opens and the dot stays off', async ({ page, sandbox }) => {
  await page.goto(sandbox.url);
  await expect(page.locator('#sheet')).toBeVisible();
  await expect(page.locator('#sheetTitle')).toHaveText('Connection profiles');
  await expect(page.locator('#connDot')).toHaveClass(/dot-off/);
});

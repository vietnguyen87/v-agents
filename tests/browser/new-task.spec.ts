import { randomUUID } from 'node:crypto';
import { test, expect } from './helpers';

// The new-task form creates and starts a task in a fresh worktree. The form stays open and
// its button disabled until the launch (worktree included) answered, so a double tap makes
// one task. The task sheet then shows the checks the agent ran and what it changed.
test('new task in a worktree: one task per double tap, then Checks and Changes', async ({ app, host, sandbox }) => {
  const title = `Check results ${randomUUID().slice(0, 8)}`;

  await app.locator('#newTaskBtn').click();
  const form = app.locator('#taskForm');
  await expect(form).toBeVisible();
  await form.locator('textarea[name="description"]').fill(`${title}\nscenario:checks`);
  await form.locator('select[name="repository_id"]').selectOption(''); // use a directory
  await expect(form.locator('details.adv')).toHaveAttribute('open', '');
  await form.locator('select[name="provider"]').selectOption('mock');
  await form.locator('select[name="mode"]').selectOption('interactive');
  await form.locator('input[name="working_dir"]').fill(sandbox.repo);
  await form.locator('select[name="isolation"]').selectOption('worktree');
  await expect(form.locator('input[name="start"]')).toBeChecked();

  await form.locator('button.primary').dblclick();
  await expect(app.locator('#sheet')).toBeHidden(); // closed once the task was created
  const card = app.locator('#taskList .task').filter({ hasText: title });
  await expect(card).toHaveCount(1);
  const tasks = await host.tasksTitled(title);
  expect(tasks).toHaveLength(1);
  host.created.push(tasks[0].id);
  await host.waitStatus(tasks[0].id, 'WAITING_FOR_INPUT');

  await card.click();
  const sheet = app.locator('#sheetContent');
  await expect(sheet.locator('dl.kv')).toContainText('(isolated worktree)');
  const checks = sheet.locator('#checks');
  await expect(checks.locator('.checkrow')).toHaveCount(3);
  await expect(checks.locator('li').filter({ hasText: 'go test ./...' }).locator('.cst')).toHaveClass(/pass/);
  const fail = checks.locator('li').filter({ hasText: 'go build ./...' });
  await expect(fail.locator('.cst')).toHaveClass(/fail/);
  await expect(fail.locator('.cmeta')).toContainText('exit 1');
  await fail.locator('button.checkrow').click();
  await expect(fail.locator('.checktail')).toContainText('undefined: foo');
  const vet = checks.locator('li').filter({ hasText: 'go vet ./...' }); // recorded without its pipe
  await expect(vet.locator('.cst')).toHaveClass(/unknown/);
  await expect(vet.locator('.cmeta')).toContainText('result unknown');
  await expect(sheet.locator('#changes')).toContainText('No changes');
});

import { randomUUID } from 'node:crypto';
import { test, expect } from './helpers';

// The new-task form creates and starts a task in a fresh worktree. The form stays open and
// its button disabled until the launch (worktree included) answered, so a double tap makes
// one task. The task sheet then shows the checks the agent ran and what it changed.
test('new task in a worktree: one task per double tap, then Checks and Changes', async ({ app, host }) => {
  const title = `Check results ${randomUUID().slice(0, 8)}`;

  const repoId = await host.demoRepository(); // registered before the form lists repositories
  await app.locator('#newTaskBtn').click();
  const form = app.locator('#taskForm');
  await expect(form).toBeVisible();
  await form.locator('textarea[name="description"]').fill(`${title}\nscenario:checks`);
  await form.locator('select[name="repository_id"]').selectOption(repoId);
  await form.locator('details.adv > summary').click(); // Agent, Mode and Isolation sit under Advanced options
  await form.locator('select[name="provider"]').selectOption('mock');
  await form.locator('select[name="mode"]').selectOption('interactive');
  await form.locator('select[name="isolation"]').selectOption('worktree');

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

// Model and effort sit in their own folded section offering what the agent takes; the
// chosen values are stored with the task and shown in the sheet's Technical details.
test('new task with a model and an effort shows them in the sheet', async ({ app, host }) => {
  const title = `Model choice ${randomUUID().slice(0, 8)}`;

  const repoId = await host.demoRepository(); // registered before the form lists repositories
  await app.locator('#newTaskBtn').click();
  const form = app.locator('#taskForm');
  await form.locator('textarea[name="description"]').fill(`${title}\nscenario:idle`);
  await form.locator('select[name="repository_id"]').selectOption(repoId);
  await form.locator('details.adv > summary').click(); // Agent, Mode and Isolation sit under Advanced options
  await form.locator('select[name="provider"]').selectOption('mock');
  const opts = form.locator('details.agentopts');
  await expect(opts).toBeVisible();
  await expect(opts).not.toHaveAttribute('open', '');
  await opts.locator('summary').click();
  await expect(form.locator('select[name="effort"] option')).toHaveText(['agent default', 'low', 'high']);
  await form.locator('input[name="model"]').fill('my-model');
  await form.locator('select[name="effort"]').selectOption('high');

  await form.locator('button.primary').click();
  await expect(app.locator('#sheet')).toBeHidden();
  const tasks = await host.tasksTitled(title);
  expect(tasks).toHaveLength(1);
  host.created.push(tasks[0].id);
  await host.waitStatus(tasks[0].id, 'WAITING_FOR_INPUT');

  await app.locator('#taskList .task').filter({ hasText: title }).click();
  const sheet = app.locator('#sheetContent');
  await sheet.locator('details.tech summary').click();
  const kv = sheet.locator('dl.kv');
  await expect(kv.locator('dt', { hasText: 'Model' }).locator('+ dd')).toHaveText('my-model');
  await expect(kv.locator('dt', { hasText: 'Effort' }).locator('+ dd')).toHaveText('high');
});

// The title sits under the instructions, outside Advanced options. Its placeholder follows
// the first line of the instructions, which becomes the title when the field is left empty;
// a typed title is used as it is. The form asks for no acceptance criteria.
test('new task title: placeholder from the instructions, typed title kept', async ({ app, host }) => {
  const id = randomUUID().slice(0, 8);
  const typed = `Short name ${id}`;

  const repoId = await host.demoRepository(); // registered before the form lists repositories
  await app.locator('#newTaskBtn').click();
  const form = app.locator('#taskForm');
  const titleField = form.locator('input[name="title"]');
  await expect(titleField).toBeVisible(); // not folded under Advanced options
  await expect(form.locator('[name="acceptance_criteria"]')).toHaveCount(0);
  await expect(titleField).toHaveAttribute('placeholder', 'First line of the instructions');
  await form.locator('textarea[name="description"]').fill(`Implement the first slice ${id}:\nscenario:idle`);
  await expect(titleField).toHaveAttribute('placeholder', `Implement the first slice ${id}`);
  await form.locator('textarea[name="description"]').fill('');
  await expect(titleField).toHaveAttribute('placeholder', 'First line of the instructions');

  await form.locator('textarea[name="description"]').fill(`Implement the first slice ${id}:\nscenario:idle`);
  await titleField.fill(typed);
  await form.locator('select[name="repository_id"]').selectOption(repoId);
  await form.locator('details.adv > summary').click(); // Agent, Mode and Isolation sit under Advanced options
  await form.locator('select[name="provider"]').selectOption('mock');
  await form.locator('button.primary').click();
  await expect(app.locator('#sheet')).toBeHidden();
  const tasks = await host.tasksTitled(typed);
  expect(tasks).toHaveLength(1);
  host.created.push(tasks[0].id);
  expect(tasks[0].acceptance_criteria).toEqual([]);
  await expect(app.locator('#taskList .task').filter({ hasText: typed })).toHaveCount(1);
});

// The description keeps its own line breaks and the leading spaces of indented lines, long
// words wrap inside the card, and the text is still escaped.
test('task sheet shows the description on separate lines', async ({ app, host }) => {
  const title = `Lines ${randomUUID().slice(0, 8)}`;
  const long = 'x'.repeat(300);
  const desc = `${title}\nscenario:idle\n\n1. first rule\n  - indented <b>rule</b>\n${long}`;

  const repoId = await host.demoRepository(); // registered before the form lists repositories
  await app.locator('#newTaskBtn').click();
  const form = app.locator('#taskForm');
  await form.locator('textarea[name="description"]').fill(desc);
  await form.locator('select[name="repository_id"]').selectOption(repoId);
  await form.locator('details.adv > summary').click(); // Agent, Mode and Isolation sit under Advanced options
  await form.locator('select[name="provider"]').selectOption('mock');
  await form.locator('button.primary').click();
  await expect(app.locator('#sheet')).toBeHidden();
  const tasks = await host.tasksTitled(title);
  expect(tasks).toHaveLength(1);
  host.created.push(tasks[0].id);
  await host.waitStatus(tasks[0].id, 'WAITING_FOR_INPUT');

  await app.locator('#taskList .task').filter({ hasText: title }).click();
  const card = app.locator('#sheetContent .card.desc');
  await expect(card).toBeVisible();
  await expect(card).toHaveText(desc, { useInnerText: true });
  await expect(card.locator('b')).toHaveCount(0);
  const box = await card.evaluate((el) => {
    const r = document.createRange();
    const lines = new Set<number>();
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      for (let i = 0; i < n.textContent!.length; i++) {
        r.setStart(n, i); r.setEnd(n, i + 1);
        for (const q of r.getClientRects()) lines.add(Math.round(q.top));
      }
    }
    const sheet = document.querySelector('#sheetContent')!;
    return { lines: lines.size, overflow: el.scrollWidth > el.clientWidth, sheetOverflow: sheet.scrollWidth > sheet.clientWidth };
  });
  expect(box.lines).toBeGreaterThanOrEqual(6); // title, scenario, blank, rule, indented, long word wrapped
  expect(box.overflow).toBe(false);
  expect(box.sheetOverflow).toBe(false);
});

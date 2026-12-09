import { test, expect, tab } from './helpers';

// An agent question (Claude's AskUserQuestion) is answered with option buttons, one
// single-select and one multi-select question; Send stays off until both have an answer.
test('answer an agent question with option buttons from the Inbox', async ({ app, host }) => {
  const t = await host.createTask('question', 'headless');
  await host.waitStatus(t.id, 'WAITING_FOR_APPROVAL');

  await tab(app, 'inbox');
  const form = app.locator(`#inboxList form[data-question][data-task="${t.id}"]`);
  await expect(form).toBeVisible();
  await expect(form.locator('fieldset')).toHaveCount(2);
  await expect(form.locator(`[data-nact="approve"]`)).toHaveCount(0); // answered, never approved
  const send = form.locator('button[type="submit"]');
  await expect(send).toBeDisabled();

  const db = form.locator('fieldset[data-q="0"]');
  await db.locator('[data-opt="SQLite"]').click();
  await db.locator('[data-opt="Postgres"]').click(); // single-select: replaces SQLite
  await expect(db.locator('[data-opt="Postgres"]')).toHaveAttribute('aria-pressed', 'true');
  await expect(db.locator('[data-opt="SQLite"]')).toHaveAttribute('aria-pressed', 'false');
  await expect(send).toBeDisabled(); // the second question has no answer yet

  const checks = form.locator('fieldset[data-q="1"]');
  await checks.locator('[data-opt="Lint"]').click();
  await checks.locator('[data-opt="Unit"]').click(); // multi-select: both stay picked
  await expect(checks.locator('[aria-pressed="true"]')).toHaveCount(2);
  await expect(send).toBeEnabled();
  await send.click();

  const done = await host.waitStatus(t.id, 'COMPLETED');
  // Multi-select answers keep the agent's option order, joined with ", ".
  expect(await host.sessionOutput(done.session_id!)).toContain(
    'answers received: {"Which checks should run?":"Unit, Lint","Which database should the task use?":"Postgres"}');
  await expect(app.locator(`#inboxList form[data-question][data-task="${t.id}"]`)).toHaveCount(0);
});

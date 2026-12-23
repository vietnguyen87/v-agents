import { test as base, expect, type APIRequestContext, type Page } from '@playwright/test';
import { randomUUID } from 'node:crypto';

// The sandbox the webServer started (see playwright.config.ts).
export type Sandbox = { url: string; token: string; repo: string };

export type Task = { id: string; title: string; status: string; mode: string; session_id?: string; repo_name?: string; worktree_live?: boolean;
  worktree_path?: string; acceptance_criteria?: string[] };
type Note = { id: string; type: string; read_at?: string | null };
export type TaskDetail = { task: Task; notifications: Note[]; approvals: { id: string; status: string }[];
  actions?: { id: string; label: string; disabled?: boolean }[]; can_reply?: boolean };

const ENDED = ['COMPLETED', 'FAILED', 'CANCELLED'];

// Host is the sandbox's API seen with its bootstrap token. Each spec creates its own tasks
// here and cancels the ones still open when it ends, so a waiting mock agent never holds one
// of the sandbox's task slots for the next spec.
export class Host {
  readonly created: string[] = [];
  constructor(readonly api: APIRequestContext, readonly sb: Sandbox) {}

  // createTask starts a mock task whose prompt picks the scenario; the title is unique so a
  // spec finds its own card among the others'. extra adds request fields (acceptance_criteria…).
  async createTask(scenario: string, mode: 'interactive' | 'headless', extra: Record<string, unknown> = {}): Promise<Task> {
    const title = `${scenario} ${randomUUID().slice(0, 8)}`;
    const res = await this.api.post('/api/v1/tasks', {
      data: { title, description: `scenario:${scenario}`, provider: 'mock', category: 'testing', mode,
        working_dir: this.sb.repo, isolation: 'auto', start: true, ...extra },
    });
    expect(res.ok(), await res.text()).toBeTruthy();
    const t = (await res.json()) as Task;
    this.created.push(t.id);
    return t;
  }

  // createRepoTask is createTask in its own worktree of the sandbox repository registered as
  // demo-service, whose configured verify command hostd runs (POST /verify): it passes, and
  // fails printing the FAIL file when the work tree has one.
  async createRepoTask(scenario: string): Promise<Task> {
    const title = `${scenario} ${randomUUID().slice(0, 8)}`;
    const res = await this.api.post('/api/v1/tasks', {
      data: { title, description: `scenario:${scenario}`, provider: 'mock', category: 'testing', mode: 'interactive',
        repository_id: await this.demoRepository(), isolation: 'worktree', start: true },
    });
    expect(res.ok(), await res.text()).toBeTruthy();
    const t = (await res.json()) as Task;
    this.created.push(t.id);
    return t;
  }

  // demoRepository registers the sandbox repository as demo-service once and returns its id;
  // specs in other workers may register it at the same time.
  async demoRepository(): Promise<string> {
    const find = async () => {
      const res = await this.api.get('/api/v1/repositories');
      expect(res.ok()).toBeTruthy();
      return ((await res.json()).repositories as { id: string; name: string }[]).find((r) => r.name === 'demo-service');
    };
    let repo = await find();
    if (!repo) {
      await this.api.post('/api/v1/repositories', { data: { path: this.sb.repo, name: 'demo-service' } });
      repo = await find();
    }
    expect(repo, 'demo-service is registered').toBeTruthy();
    return repo!.id;
  }

  async task(id: string): Promise<TaskDetail> {
    const res = await this.api.get(`/api/v1/tasks/${id}`);
    expect(res.ok(), await res.text()).toBeTruthy();
    return (await res.json()) as TaskDetail;
  }

  // waitVerifyIdle polls the API until no verify run of the task is in progress.
  async waitVerifyIdle(id: string): Promise<void> {
    await expect.poll(async () => (await (await this.api.get(`/api/v1/tasks/${id}/checks`)).json()).verify?.running,
      { timeout: 20_000 }).toBe(false);
  }

  async tasksTitled(title: string): Promise<Task[]> {
    const res = await this.api.get('/api/v1/tasks');
    expect(res.ok()).toBeTruthy();
    return ((await res.json()).tasks as Task[]).filter((t) => t.title === title);
  }

  // waitStatus polls the API (not the page) until the task reaches one of the statuses.
  async waitStatus(id: string, ...want: string[]): Promise<Task> {
    let last: Task | undefined;
    await expect.poll(async () => (last = (await this.task(id)).task).status, { timeout: 20_000 }).toMatch(new RegExp(`^(${want.join('|')})$`));
    return last!;
  }

  async sessionOutput(sessionId: string): Promise<string> {
    const res = await this.api.get(`/api/v1/sessions/${sessionId}/output?lines=200`);
    expect(res.ok()).toBeTruthy();
    return (await res.json()).output as string;
  }

  async cancelOpen(): Promise<void> {
    for (const id of this.created) {
      const { task } = await this.task(id);
      if (!ENDED.includes(task.status)) await this.api.post(`/api/v1/tasks/${id}/cancel`);
    }
  }
}

export const test = base.extend<{ sandbox: Sandbox; host: Host; app: Page }>({
  sandbox: async ({}, use) => {
    const { SANDBOX_URL: url, SANDBOX_TOKEN: token, SANDBOX_REPO: repo } = process.env;
    if (!url || !token || !repo) throw new Error('sandbox not started: run through playwright.config.ts');
    await use({ url, token, repo });
  },
  host: async ({ playwright, sandbox }, use) => {
    const api = await playwright.request.newContext({
      baseURL: sandbox.url,
      extraHTTPHeaders: { Authorization: `Bearer ${sandbox.token}` },
    });
    const host = new Host(api, sandbox);
    await use(host);
    await host.cancelOpen();
    await api.dispose();
  },
  // app is the web app opened with the token from a one-time #token= link, connected.
  app: async ({ page, sandbox }, use) => {
    await page.goto(`${sandbox.url}/#token=${encodeURIComponent(sandbox.token)}`);
    await expect(page.locator('#connDot')).toHaveClass(/dot-on/);
    await use(page);
  },
});

export { expect };

// tab switches the app's bottom tab bar.
export async function tab(page: Page, name: 'work' | 'terminal' | 'resources' | 'chat' | 'inbox') {
  await page.locator(`#tabbar button[data-tab="${name}"]`).click();
  await expect(page.locator(`#view-${name}`)).toHaveClass(/active/);
}

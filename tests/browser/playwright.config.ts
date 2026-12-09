import { defineConfig, devices } from '@playwright/test';

// The specs drive the phone web app against `hostd --sandbox-serve`: a throwaway hostd with a
// temp data dir, a private tmux server and a temp git repository; the specs use only the mock
// agent. Its one JSON line gives the URL, token and repository; the named groups land in
// process.env (SANDBOX_URL, SANDBOX_TOKEN, SANDBOX_REPO). Specs create their tasks via the API.
export default defineConfig({
  testDir: '.',
  timeout: 60_000,
  expect: { timeout: 15_000 },
  forbidOnly: !!process.env.CI,
  retries: 0,
  // One sandbox serves every worker; each spec looks only at the task it created. Keep
  // workers below the sandbox's agents.max_concurrent_tasks (4), or tasks start QUEUED.
  // CI runners have 2 vCPUs.
  workers: process.env.CI ? 2 : 3,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  use: {
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [
    // WebKit with the iPhone preset: closest to the phone's Safari that runs headless here.
    // It covers the app's logic and state, not iOS-only behaviour (Home Screen, Web Push).
    { name: 'iphone-webkit', use: { ...devices['iPhone 15'] } },
  ],
  webServer: {
    // exec: SIGTERM reaches hostd itself, which removes the sandbox and its tmux server.
    command: 'GOTOOLCHAIN=local go build -o .bin/hostd ../../cmd/hostd && exec ./.bin/hostd --sandbox-serve',
    wait: {
      stdout: /\{"url":"(?<sandbox_url>[^"]+)","token":"(?<sandbox_token>[^"]+)","repo":"(?<sandbox_repo>[^"]+)"\}/,
    },
    timeout: 180_000,
    gracefulShutdown: { signal: 'SIGTERM', timeout: 15_000 },
  },
});

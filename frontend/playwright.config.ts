import { defineConfig, devices } from '@playwright/test';

// STUDIO_E2E_PORT moves the local dev server off 5173 when that port is taken.
// STUDIO_LIVE_URL points the run at a real Studio (e2e/live/*): no dev server.
// STUDIO_FORCE_V2=1 serves Studio with studio_v2 on whatever each spec mocks for /api/config.
const forceV2 = process.env.STUDIO_FORCE_V2 === '1';
const port = Number(process.env.STUDIO_E2E_PORT ?? (forceV2 ? 5174 : 5173));
const localUrl = `http://localhost:${port}`;
const liveUrl = process.env.STUDIO_LIVE_URL;

export default defineConfig({
  testDir: './e2e',
  // The mocked suite never reaches a real Studio: e2e/live/* runs only when pointed at one.
  testIgnore: liveUrl ? undefined : ['live/**'],
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  // The first request for a page makes Vite compile its modules; on a busy machine that outlasts the 5 s default.
  expect: { timeout: 10_000 },
  globalSetup: liveUrl ? undefined : './e2e/warmVite.ts',
  retries: process.env.CI ? 2 : 0,
  workers: process.env.CI ? 1 : undefined,
  reporter: 'html',
  use: {
    baseURL: liveUrl ?? localUrl,
    trace: 'on-first-retry',
    screenshot: 'only-on-failure',
    // A live stack on plain http under a made-up host needs Chromium flags such
    // as --host-resolver-rules and --unsafely-treat-insecure-origin-as-secure.
    launchOptions: { args: process.env.STUDIO_LIVE_BROWSER_ARGS?.split('\n').filter(Boolean) ?? [] },
  },
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'] },
    },
  ],
  webServer: liveUrl
    ? undefined
    : {
        command: `${forceV2 ? 'VITE_FORCE_V2=1 ' : ''}npm run dev -- --port ${port} --strictPort`,
        url: localUrl,
        reuseExistingServer: !process.env.CI,
        timeout: 30000,
      },
});

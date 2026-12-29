import { execFileSync } from 'node:child_process';
import { existsSync, mkdtempSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test, expect, type Page, type Route } from '@playwright/test';
import { screensWorld } from './screensWorld';

// EXC-1407: a panel's file that cannot be fetched must not cost an upload or typed text. Only a
// built Studio tells the page that a file failed (the dev server does not), so this file builds one
// and serves it in place of the dev server.

test.describe.configure({ mode: 'default' });

const APP_PANEL = /\/assets\/AppPanel-[\w-]+\.js$/;
const BUCKET = { id: 'bk1', projectId: 'p1', name: 'avatars', public: false, createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' };

let built = '';

test.beforeAll(() => {
  test.setTimeout(180_000);
  built = mkdtempSync(join(tmpdir(), 'studio-built-'));
  execFileSync('npx', ['vite', 'build', '--outDir', built, '--emptyOutDir', '--logLevel', 'error'], {
    cwd: fileURLToPath(new URL('..', import.meta.url)),
  });
});

test.afterAll(() => {
  if (built) rmSync(built, { recursive: true, force: true });
});

const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });

// As the web server does: a missing asset is a 404, every other address is the page.
const fromBuild = (route: Route) => {
  const { pathname } = new URL(route.request().url());
  const file = join(built, pathname);
  if (existsSync(file) && statSync(file).isFile()) return route.fulfill({ path: file });
  if (pathname.startsWith('/assets/')) return route.fulfill({ status: 404 });
  return route.fulfill({ path: join(built, 'index.html') });
};

async function openStudio(page: Page, address: string, { savesData = false } = {}) {
  // With this the browser asks to save data, so a file is asked for only by a click.
  if (savesData) await page.addInitScript(() => Object.defineProperty(navigator, 'connection', { value: { saveData: true } }));
  await page.route('**/*', fromBuild);
  await screensWorld(page);
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', appHosting: true, storage: true, features: {} })));
  await page.route('**/api/projects/p1/storage/buckets', (route) => route.fulfill(json([BUCKET])));
  await page.route('**/api/projects/p1/storage/buckets/avatars/objects*', (route) => route.fulfill(json({ objects: [], prefixes: [] })));
  await page.goto(address);
}

const openApp = (page: Page) => page.getByRole('region', { name: 'Services rail' }).getByRole('link', { name: /^api/ }).first().click();
const saidItFailed = (page: Page) => expect(page.getByText('This part of the page could not be shown')).toBeVisible();
const mark = (page: Page) => page.evaluate(() => { document.body.dataset.sameLoad = 'yes'; });
const expectSamePage = async (page: Page) => expect(await page.evaluate(() => document.body.dataset.sameLoad)).toBe('yes');

test('a panel file that fails while an upload runs leaves the page and the upload alone', async ({ page }) => {
  await openStudio(page, '/project/p1?service=storage%3Aavatars', { savesData: true });
  await page.route(APP_PANEL, (route) => route.abort());
  await page.route(/\/upload-url$/, (route) => route.fulfill(json({ url: '/api/upload-target', headers: {} })));
  await page.route('**/api/upload-target', () => undefined); // never answers: the upload keeps running
  let cutOff = false;
  page.on('requestfailed', (request) => { cutOff ||= request.url().endsWith('/api/upload-target'); });
  const sent = page.waitForRequest('**/api/upload-target');
  await page.getByLabel('Choose files to upload').setInputFiles({ name: 'a.txt', mimeType: 'text/plain', buffer: Buffer.from('hello') });
  await sent;
  await mark(page);

  await openApp(page);

  await saidItFailed(page);
  await expectSamePage(page);
  expect(cutOff).toBe(false);
});

test('a panel file that fails while typed text is on screen leaves the page and the text alone', async ({ page }) => {
  await openStudio(page, '/project/p1', { savesData: true });
  await page.route(APP_PANEL, (route) => route.abort());
  await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
  // Stands for any field that stays on screen while another part is opened.
  await page.evaluate(() => document.body.append(Object.assign(document.createElement('textarea'), { id: 'draft' })));
  await page.locator('#draft').fill('half a page of text');
  await mark(page);

  await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /^api/ }).first().click();

  await saidItFailed(page);
  await expectSamePage(page);
  await expect(page.locator('#draft')).toHaveValue('half a page of text');
});

test('the panels are fetched once the page has drawn, before anyone opens them', async ({ page }) => {
  const asked: string[] = [];
  page.on('request', (request) => asked.push(new URL(request.url()).pathname));
  await openStudio(page, '/project/p1');
  await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();

  await expect.poll(() => asked.filter((path) => APP_PANEL.test(path)).length).toBeGreaterThan(0);
});

test('a file nobody asked for that fails does not reload the page', async ({ page }) => {
  let failures = 0;
  await openStudio(page, '/login');
  await page.route(APP_PANEL, async (route) => {
    // Held until the page has been marked, so a reload after the failure would be seen.
    await expect.poll(() => page.evaluate(() => document.body.dataset.sameLoad)).toBe('yes');
    failures += 1;
    await route.abort();
  });
  await page.goto('/project/p1');
  await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
  await mark(page);

  await expect.poll(() => failures).toBe(1);
  await page.waitForTimeout(1000); // time for a reload to happen, if one were coming
  await expectSamePage(page);
});

test('a panel that failed opens again without a reload once the network is back', async ({ page }) => {
  await openStudio(page, '/project/p1', { savesData: true });
  let offline = true;
  await page.route(APP_PANEL, (route) => (offline ? route.abort() : route.fallback()));
  await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
  // Unsaved text holds off the automatic reload, so the message is shown at once.
  await page.evaluate(() => document.body.append(Object.assign(document.createElement('textarea'), { id: 'draft' })));
  await page.locator('#draft').fill('text');
  await mark(page);
  await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /^api/ }).first().click();
  await saidItFailed(page);

  offline = false;
  await page.getByRole('region', { name: 'Services rail' }).getByRole('link', { name: /Database/ }).click();
  await expect(page.getByRole('region', { name: 'Database panel' })).toBeVisible();
  await openApp(page);

  await expect(page.getByRole('region', { name: 'api panel' })).toBeVisible();
  await expectSamePage(page);
});

test('a panel still waiting for its file shows that it is loading and can be closed', async ({ page }) => {
  await openStudio(page, '/project/p1', { savesData: true });
  await page.route(APP_PANEL, () => undefined); // never answers
  await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /^api/ }).first().click();
  await expect(page.getByRole('status', { name: 'Loading' })).toBeVisible();

  await page.getByRole('button', { name: 'Close panel' }).click();

  await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
  await expect(page.getByRole('status', { name: 'Loading' })).toHaveCount(0);
});

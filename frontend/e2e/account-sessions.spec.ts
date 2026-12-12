import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockCloudMode } from './helpers';

// EXC-990: the account security page lists the browser sessions; "Sign out everywhere else" ends the
// other browser's session, which is then sent to sign in again. The server is a shared in-test stand-in.
const LAPTOP = { id: 'aaaaaaaa-0000-4000-8000-000000000001', method: 'two-step', network: '203.0.113.0/24', agent: 'Firefox on Linux', createdAt: '2026-12-12T08:00:00Z' };
const PHONE = { id: 'aaaaaaaa-0000-4000-8000-000000000002', method: 'oauth-github', network: '198.51.100.0/24', agent: 'Safari on iOS', createdAt: '2026-12-12T07:00:00Z' };

function json(body: unknown, status = 200) {
  return { status, contentType: 'application/json', body: JSON.stringify(body) };
}

async function serveAccount(page: Page, mine: typeof LAPTOP, live: Set<string>) {
  await loginAs(page, { id: 'u1', username: 'dev', email: 'dev@test.com', role: 'user' });
  await mockCloudMode(page);
  const alive = () => live.has(mine.id);
  await page.route('**/api/auth/mfa/', (route) => route.fulfill(alive() ? json({ enabled: true, recoveryCodesLeft: 9 }) : json({ error: 'authentication required' }, 401)));
  await page.route('**/api/auth/sessions/**', (route) => {
    if (!alive()) return route.fulfill(json({ error: 'authentication required' }, 401));
    const request = route.request();
    if (request.method() === 'POST' && request.url().endsWith('/revoke-others')) {
      const ended = live.size - 1;
      for (const id of [...live]) if (id !== mine.id) live.delete(id);
      return route.fulfill(json({ ended }));
    }
    const sessions = [LAPTOP, PHONE].filter((s) => live.has(s.id)).map((s) => ({ ...s, current: s.id === mine.id }));
    return route.fulfill(json({ sessions }));
  });
}

test('sign out everywhere else ends the other browser and keeps this one', async ({ browser }) => {
  const live = new Set([LAPTOP.id, PHONE.id]);
  const laptop = await (await browser.newContext()).newPage();
  const phone = await (await browser.newContext()).newPage();
  await serveAccount(laptop, LAPTOP, live);
  await serveAccount(phone, PHONE, live);

  await phone.goto('/account/security');
  await expect(phone.getByTestId(`session-${PHONE.id}`)).toContainText('This browser');

  await laptop.goto('/account/security');
  await expect(laptop.getByTestId('recovery-codes-left')).toContainText('9 recovery codes left');
  await expect(laptop.getByTestId(`session-${LAPTOP.id}`)).toContainText('This browser');
  await expect(laptop.getByTestId(`session-${PHONE.id}`)).toContainText('Safari on iOS');
  await laptop.getByRole('button', { name: 'Sign out everywhere else' }).click();
  await expect(laptop.getByRole('status').filter({ hasText: 'Signed out' })).toContainText('Signed out 1 other session');
  await expect(laptop.getByTestId(`session-${PHONE.id}`)).toHaveCount(0);
  await expect(laptop.getByTestId(`session-${LAPTOP.id}`)).toBeVisible();

  await phone.reload();
  await expect(phone).toHaveURL(/\/login$/);
});

test('a platform admin without two-step sign-in sees only its set-up', async ({ page }) => {
  const admin = { id: 'u-admin', username: 'boss', email: 'boss@test.com', role: 'platform_admin' };
  await loginAs(page, admin);
  await mockCloudMode(page);
  await page.route('**/api/auth/me', (route) => route.fulfill(json({ ...admin, mfaEnrollmentRequired: true })));
  await page.goto('/admin');
  await expect(page.getByTestId('staff-enrolment-gate')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Set up two-step sign-in' })).toBeVisible();
  await expect(page.getByTestId('staff-enrolment-gate')).toContainText('admin console and the rest of Studio stay closed');
});

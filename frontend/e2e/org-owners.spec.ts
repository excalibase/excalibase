import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// Handing an organization over leaves the person who did it an Owner; the new accountable owner lowers and removes them.

const FORMER = { id: 'u-former', username: 'former', email: 'former@test.com', role: 'user' };
const NEXT = { id: 'u-next', username: 'next', email: 'next@test.com', role: 'user' };
const ORG = 'org-team';
const PASSWORD = ['Acct', '9', 'pass'].join('');

const POLICIES = ['ViewerAccess', 'DeveloperAccess', 'AdminAccess', 'OwnerAccess']
  .map((id) => ({ id, name: id, managed: true, version: 1, denyBearing: false }));

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const member = (user: typeof FORMER, role: string) => ({ orgId: ORG, userId: user.id, role, email: user.email, username: user.username });

// A stand-in that keeps the organization between calls and refuses what the server refuses of an accountable owner.
async function mockOrganization(page: Page) {
  const state = { ownerId: FORMER.id, members: [member(FORMER, 'owner')], calls: [] as string[] };
  const org = () => ({ id: ORG, name: 'Acme team', slug: 'acme', tier: 'FREE', ownerId: state.ownerId, role: 'owner' });
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: { accountdelete: true } })));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/auth/mfa/', (route) => route.fulfill(json({ enabled: false })));
  await page.route('**/api/auth/sessions/', (route) => route.fulfill(json({ sessions: [] })));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([org()])));
  await page.route(`**/api/orgs/${ORG}`, (route) => route.fulfill(json(org())));
  await page.route(`**/api/orgs/${ORG}/my-access`, (route) => route.fulfill(json({ actions: { 'iam:InviteMember': true, 'iam:UpdateMember': true, 'iam:RemoveMember': true, 'iam:WritePolicy': true } })));
  await page.route(`**/api/orgs/${ORG}/iam/**`, (route) => {
    const url = route.request().url();
    if (route.request().method() !== 'GET') {
      state.calls.push(`${route.request().method()} ${url.split('/iam/')[1]}`);
      return route.fulfill(json({}));
    }
    if (url.endsWith('/iam/policies/')) return route.fulfill(json({ policies: POLICIES }));
    const holds = url.includes(`/members/${FORMER.id}/`) ? [{ policy: 'OwnerAccess', managed: true, scope: '*', denyBearing: false }] : [];
    return route.fulfill(json({ attachments: holds }));
  });
  await page.route(`**/api/orgs/${ORG}/invites`, (route) => route.fulfill(json([])));
  await page.route(`**/api/orgs/${ORG}/members`, (route) => {
    if (route.request().method() !== 'POST') return route.fulfill(json(state.members));
    // The invited person accepts at once.
    state.members.push(member(NEXT, 'admin'));
    return route.fulfill(json({ status: 'pending', inviteLink: '/invite/abc', emailed: true }, 201));
  });
  await page.route(`**/api/orgs/${ORG}/members/*`, (route) => {
    // A removal names the role the page showed in the query.
    const id = new URL(route.request().url()).pathname.split('/').pop() ?? '';
    const method = route.request().method();
    state.calls.push(`${method} ${id}`);
    if (id === state.ownerId) return route.fulfill(json({ error: 'the accountable owner stays an owner of the organization; transfer ownership first' }, 409));
    if (method === 'DELETE') state.members = state.members.filter((m) => m.userId !== id);
    else state.members = state.members.map((m) => (m.userId === id ? { ...m, role: route.request().postDataJSON().role } : m));
    return route.fulfill(json({ status: 'done' }));
  });
  await page.route('**/api/auth/account/deletion-preview', (route) => route.fulfill(json({
    soloOrgs: [], sharedOrgs: state.ownerId === FORMER.id ? [{ id: ORG, name: 'Acme team', otherMembers: 1 }] : [],
    projects: [], protectedProjects: [], unscheduledProjects: [], teamKeys: [], keys: [],
    suspended: false, lastAdmin: false, canDelete: state.ownerId !== FORMER.id, graceDays: 7,
  })));
  await page.route(`**/api/orgs/${ORG}/transfer-ownership`, (route) => {
    state.ownerId = route.request().postDataJSON().userId;
    state.members = state.members.map((m) => (m.userId === state.ownerId ? { ...m, role: 'owner' } : m));
    return route.fulfill(json({ status: 'transferred', orgId: ORG, ownerId: state.ownerId }));
  });
  return state;
}

async function signIn(page: Page, user: typeof FORMER) {
  await loginAs(page, user);
  await page.route('**/api/auth/me', (route) => route.fulfill(json(user)));
}

test('invite, hand over, then the new owner lowers and removes the former owner', async ({ page }) => {
  const state = await mockOrganization(page);
  await signIn(page, FORMER);
  const usersPage = `/orgs/${ORG}?tab=members`;

  await page.goto(usersPage);
  await page.getByLabel('Email').fill(NEXT.email);
  await page.getByRole('button', { name: 'Send invite' }).click();
  await expect(page.getByRole('row', { name: /next@test\.com/ })).toBeVisible();

  await page.goto('/account/security');
  const transfer = page.getByTestId(`transfer-${ORG}`);
  await expect(transfer.getByTestId('transfer-stays-owner')).toContainText('You stay an Owner');
  await transfer.getByLabel('New owner').selectOption(NEXT.id);
  await transfer.getByLabel('Your password').fill(PASSWORD);
  await transfer.getByRole('button', { name: 'Transfer ownership' }).click();
  await expect(page.getByTestId('transfer-done')).toContainText('You stay an Owner');

  // The new owner signs in; the stand-in keeps what happened.
  await signIn(page, NEXT);
  await page.goto(usersPage);
  const own = page.getByRole('row', { name: /next@test\.com/ });
  await expect(own).toContainText('hand the organization over first');
  await expect(own.getByRole('combobox')).toHaveCount(0);

  await page.getByLabel('Role for former').selectOption('developer');
  const question = page.getByRole('dialog', { name: 'Lower an owner' });
  await expect(question).toContainText('Lower former from Owner to Developer?');
  expect(state.calls).toEqual([]);
  await question.getByRole('button', { name: 'Lower to Developer' }).click();
  await expect(page.getByLabel('Role for former')).toHaveValue('developer');
  await page.getByRole('button', { name: 'Remove former' }).click();
  await page.getByTestId('modal-confirm').click();
  await expect(page.getByRole('row', { name: /former@test\.com/ })).toHaveCount(0);
  await expect(page.getByTestId('org-action-error')).toHaveCount(0);
  expect(state.calls).toEqual([`PATCH ${FORMER.id}`, `DELETE ${FORMER.id}`]);
});

// Two Owners; the signed-in one is the accountable owner.
async function openWithTwoOwners(page: Page) {
  const state = await mockOrganization(page);
  state.ownerId = NEXT.id;
  state.members = [member(FORMER, 'owner'), member(NEXT, 'owner')];
  await signIn(page, NEXT);
  await page.goto(`/orgs/${ORG}?tab=members`);
  return state;
}

test('by keyboard: one arrow key on an Owner asks first, and Escape or Enter leaves them Owner', async ({ page }) => {
  const state = await openWithTwoOwners(page);
  const box = page.getByLabel('Role for former');
  for (const key of ['Escape', 'Enter']) {
    await box.focus();
    await page.keyboard.press('ArrowDown');
    await expect(page.getByTestId('modal-cancel')).toBeFocused();
    await page.keyboard.press(key);
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(box).toHaveValue('owner');
    await expect(box).toBeFocused();
  }
  expect(state.calls).toEqual([]);
});

test('a session that ends while the question is open leads to sign in', async ({ page }) => {
  await openWithTwoOwners(page);
  await page.getByLabel('Role for former').selectOption('viewer');
  await expect(page.getByRole('dialog')).toBeVisible();
  const gone = json({ error: 'unauthorized' }, 401);
  await page.route('**/api/auth/me', (route) => route.fulfill(gone));
  await page.route(`**/api/orgs/${ORG}/members/*`, (route) => route.fulfill(gone));
  const sent = page.waitForRequest((request) => request.method() === 'PATCH');
  await page.getByTestId('modal-confirm').click();
  await sent;
  await expect(page).toHaveURL(/\/login/);
});

test('another Owner lowers the person while the question is open: the old change is not sent', async ({ page }) => {
  const state = await openWithTwoOwners(page);
  await page.getByLabel('Role for former').selectOption('admin');
  const question = page.getByRole('dialog', { name: 'Lower an owner' });
  await expect(question).toContainText('Copied secret keys and database passwords keep working.');
  state.members = state.members.map((m) => (m.userId === FORMER.id ? { ...m, role: 'viewer' } : m));
  await question.getByRole('button', { name: 'Lower to Admin' }).click();
  await expect(page.getByTestId('org-action-error')).toHaveText('former is no longer an Owner. Nothing was sent.');
  await expect(page.getByLabel('Role for former')).toHaveValue('viewer');
  expect(state.calls).toEqual([]);
});

test('under Edit policies, Detach and Attach on an Owner ask first', async ({ page }) => {
  const state = await openWithTwoOwners(page);
  await page.getByRole('button', { name: 'Edit policies for former' }).click();
  const question = page.getByRole('dialog', { name: 'Lower an owner' });

  await page.getByRole('button', { name: 'Attach', exact: true }).click();
  await expect(question).toContainText('Lower former from Owner to Viewer?');
  await question.getByTestId('modal-cancel').click();
  await page.getByRole('button', { name: 'Detach OwnerAccess' }).click();
  await expect(question).toContainText('Detach OwnerAccess from former? They stop being an Owner.');
  expect(state.calls).toEqual([]);
  await question.getByRole('button', { name: 'Detach' }).click();
  await expect.poll(() => state.calls).toEqual([`DELETE members/${FORMER.id}/policies/OwnerAccess?scope=*&seenRole=owner`]);
});


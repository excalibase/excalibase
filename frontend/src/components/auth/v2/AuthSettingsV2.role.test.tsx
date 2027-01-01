import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen } from '@testing-library/react';
import { api } from '../../../api/client';
import { database, plane, renderTab, resetPlane, settle } from '../../services/v2/dbTabTestKit';
import { AuthSettingsV2 } from './AuthSettingsV2';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const SETTINGS = '/projects/p1/auth-settings';
const asked = () => vi.mocked(api.get).mock.calls.some(([url]) => url === SETTINGS);

beforeEach(() => {
  resetPlane();
  plane.routes['/provision/p1'] = database();
  plane.routes[SETTINGS] = { siteUrl: 'https://app.example.com', requireEmailVerification: false };
  plane.routes['/projects/p1/auth-providers'] = { providers: [] };
  plane.routes['/projects/p1/auth-hooks'] = { secretSet: false, canChange: false, hooks: [] };
});

// The server's own refusal of a role that is too low.
function refuse() {
  const plain = vi.mocked(api.get).getMockImplementation()!;
  vi.mocked(api.get).mockImplementation(((url: string) => (url === SETTINGS
    ? Promise.reject(Object.assign(new Error('x'), { response: { status: 403, data: { error: 'insufficient project role' } } }))
    : plain(url))) as never);
}

const open = () => renderTab(<AuthSettingsV2 />, '/project/p1');

describe('the Auth settings by role', () => {
  test('a Viewer the server refuses reads which role it needs, not a load error', async () => {
    plane.role = 'viewer';
    refuse();
    open();
    expect(await screen.findByTestId('role-hidden')).toHaveTextContent('You are a Viewer on this project. The auth settings need the Developer role or above.');
    await settle();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Loading the auth settings')).not.toBeInTheDocument();
  });

  // Studio reads the organization's role: "custom" for somebody with a policy only, "viewer" for a Viewer with one more.
  test.each([
    ['somebody without a role in the organization', 'custom'],
    ['a Viewer of the organization', 'viewer'],
  ])('%s who is Developer of this project sees the settings', async (_who, role) => {
    plane.role = role;
    open();
    expect(await screen.findByLabelText('Site URL')).toHaveValue('https://app.example.com');
    await settle();
    expect(screen.queryByTestId('role-hidden')).not.toBeInTheDocument();
  });

  test('a Viewer is told of a break as a break, and can try again', async () => {
    plane.role = 'viewer';
    plane.failing.add(SETTINGS);
    open();
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeInTheDocument();
    await settle();
    expect(screen.queryByTestId('role-hidden')).not.toBeInTheDocument();
  });

  test('a refusal that is faster than the role waits for it, without an error in between', async () => {
    plane.role = 'viewer';
    refuse();
    let roleArrives = () => {};
    const arrived = new Promise<void>((resolve) => { roleArrives = resolve; });
    const plain = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/orgs') await arrived;
      return plain(url);
    }) as never);
    open();
    await settle();
    expect(screen.getByLabelText('Loading the auth settings')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument();
    roleArrives();
    expect(await screen.findByTestId('role-hidden')).toBeInTheDocument();
  });

  test('a Developer sees the settings as before', async () => {
    plane.role = 'developer';
    open();
    expect(await screen.findByLabelText('Site URL')).toHaveValue('https://app.example.com');
    expect(screen.queryByTestId('role-hidden')).not.toBeInTheDocument();
  });

  test('when the role cannot be read the server decides', async () => {
    plane.failing.add('/provision/p1');
    open();
    expect(await screen.findByLabelText('Site URL')).toBeInTheDocument();
    expect(asked()).toBe(true);
  });
});

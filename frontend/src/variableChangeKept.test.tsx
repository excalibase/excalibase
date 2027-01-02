import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, cleanup, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from './api/client';
import { useAuthStore } from './stores/auth-store';
import { database, plane, renderTab, resetPlane } from './components/services/v2/dbTabTestKit';
import { AppPanel } from './components/services/v2/AppPanel';
import { reloadWouldLoseWork } from './utils/reloadSafety';
import { useVariableDrafts } from './components/services/v2/app/variableDrafts';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const APP = '/projects/p1/apps/web';
const plain = (name: string, value: string) => ({ name, kind: 'literal', value });
const secret = (name: string) => ({ name, kind: 'secret', secret: { name } });
const ref = (variable: string) => ({ name: 'DB', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'app', variable } });
const store = (env: unknown[]) => { plane.routes[APP] = { id: 'web', projectId: 'p1', name: 'web', image: 'x:1', env, port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1 }; };
const open = (tab: string) => renderTab(<AppPanel projectId="p1" appId="web" tab={tab} onTab={vi.fn()} onClose={vi.fn()} />);
const wait = (ms = 120) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
const press = async (name: string) => userEvent.click(await screen.findByRole('button', { name }));
const value = () => screen.getByLabelText('Value');
const retype = async (text: string) => { await userEvent.clear(value()); if (text) await userEvent.type(value(), text); };
const change = async (name: string, text: string) => { await press(`Edit ${name}`); await retype(text); };
const asks = () => !window.dispatchEvent(new Event('beforeunload', { cancelable: true }));
const sentEnv = () => (vi.mocked(api.patch).mock.calls.at(-1)![1] as { env: { name: string; value?: string }[] }).env;
// The server's answer, held back until go() or no().
const heldSave = () => {
  const held = { go: () => undefined as void, no: () => undefined as void };
  vi.mocked(api.patch).mockImplementation(((_: string, body: { env: unknown[] }) => new Promise((yes, refuse) => {
    held.go = () => { store(body.env); yes({ data: plane.routes[APP] }); };
    held.no = () => refuse(new Error('no'));
  })) as never);
  return held;
};

beforeEach(() => {
  cleanup(); resetPlane(); useVariableDrafts.setState({ typed: {} }); plane.config = { appHosting: true };
  localStorage.setItem('auth_user', JSON.stringify({ id: '1' }));
  plane.routes['/provision/p1'] = database({ databaseName: 'app' }); plane.routes['/provision'] = [plane.routes['/provision/p1']];
  plane.routes['/projects'] = []; plane.routes[`${APP}/deploys*`] = [];
  store([plain('LOG_LEVEL', 'info'), plain('MODE', 'a'), secret('API_KEY'), ref('DATABASE_URL')]);
  vi.mocked(api.patch).mockImplementation(((_: string, body: { env: unknown[] }) => { store(body.env); return Promise.resolve({ data: plane.routes[APP] }); }) as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
});

describe('a typed change of a variable that exists', () => {
  test('is still there after another tab, and the other tab names it', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); expect(screen.getByText('not saved')).toBeInTheDocument(); v.unmount();
    const d = open('deploys'); expect(await screen.findByText(/The change of LOG_LEVEL is not saved yet/)).toBeInTheDocument(); d.unmount();
    open('variables'); await screen.findByRole('form', { name: 'Edit LOG_LEVEL' }); expect(value()).toHaveValue('debug');
  });
  test('a changed reference is still there after another tab', async () => {
    const v = open('variables'); await press('Edit DB'); await userEvent.selectOptions(await screen.findByLabelText('Reference a database variable'), 'PGHOST'); v.unmount();
    open('variables'); await screen.findByRole('form', { name: 'Edit DB' }); expect(screen.getByLabelText('Reference a database variable')).toHaveValue('PGHOST');
  });
  test('a secret is kept in the open page only and never shown', async () => {
    const log = vi.spyOn(console, 'log'); const v = open('variables'); await change('API_KEY', 'sk_typed'); v.unmount();
    const d = open('deploys'); await screen.findByText(/The change of API_KEY/); expect(document.body.innerHTML).not.toContain('sk_typed');
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href, log.mock.calls])).not.toContain('sk_typed'); d.unmount();
    open('variables'); await screen.findByRole('form', { name: 'Edit API_KEY' }); expect(value()).toHaveValue('sk_typed'); expect(value()).toHaveAttribute('type', 'password');
  });
  test('editing a second variable does not lose the first', async () => {
    open('variables'); await change('LOG_LEVEL', 'debug'); await change('MODE', 'b'); await press('Edit LOG_LEVEL'); expect(value()).toHaveValue('debug');
  });
  test('saved, cancelled or typed back: nothing is kept and a reload asks nothing; before that it asks', async () => {
    open('variables'); await change('LOG_LEVEL', 'debug'); expect(asks()).toBe(true); await retype('info'); expect(asks()).toBe(false);
    await retype('x'); await press('Cancel'); expect(asks()).toBe(false);
    await change('LOG_LEVEL', 'debug'); await press('Save variable'); await waitFor(() => expect(asks()).toBe(false)); expect(screen.queryByText('not saved')).toBeNull();
  });
  test('the save is refused: what was typed stays', async () => {
    vi.mocked(api.patch).mockRejectedValue(new Error('no')); const v = open('variables'); await change('LOG_LEVEL', 'debug'); await press('Save variable'); await wait(); v.unmount();
    open('variables'); await screen.findByRole('form', { name: 'Edit LOG_LEVEL' }); expect(value()).toHaveValue('debug');
  });
  test('changed by somebody else meanwhile: says so, keeps what was typed', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); v.unmount(); store([plain('LOG_LEVEL', 'warn')]);
    open('variables'); expect(await screen.findByText(/LOG_LEVEL was changed meanwhile/)).toBeInTheDocument(); expect(value()).toHaveValue('debug');
  });
  test('deleted by somebody else meanwhile: says so, and saving adds it again', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); v.unmount(); store([plain('MODE', 'a')]);
    open('variables'); expect(await screen.findByText(/LOG_LEVEL was deleted meanwhile/)).toBeInTheDocument();
    if (screen.getByRole<HTMLInputElement>('checkbox').checked) await userEvent.click(screen.getByRole('checkbox'));
    await press('Save variable'); await waitFor(() => expect(sentEnv().map((e) => e.name)).toEqual(['MODE', 'LOG_LEVEL']));
  });
  test('another person signs in: nothing is left', async () => {
    const v = open('variables'); await change('API_KEY', 'sk_typed'); v.unmount();
    act(() => useAuthStore.setState({ user: { id: '2', username: 'x', email: 'x', role: 'user' } } as never)); expect(JSON.stringify(useVariableDrafts.getState())).not.toContain('sk_typed');
  });
});

describe('a typed change, ways the plan did not name', () => {
  test('deleted by the person themself: the change goes with the variable', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); await press('Delete LOG_LEVEL'); await press('Delete variable');
    await waitFor(() => expect(sentEnv().map((e) => e.name)).not.toContain('LOG_LEVEL')); await wait();
    expect(screen.queryByText(/was deleted meanwhile/)).toBeNull(); expect(asks()).toBe(false); v.unmount();
    open('deploys'); await wait(); expect(screen.queryByText(/is not saved yet/)).toBeNull();
  });
  test('the delete is refused: the change stays', async () => {
    vi.mocked(api.patch).mockRejectedValue(new Error('no')); open('variables'); await change('LOG_LEVEL', 'debug'); await press('Delete LOG_LEVEL'); await press('Delete variable'); await wait();
    expect(value()).toHaveValue('debug'); expect(asks()).toBe(true);
  });
  test('typed on while the save is under way: the newer text stays and is not called somebody else\'s', async () => {
    const held = heldSave(); open('variables'); await change('LOG_LEVEL', 'debug'); await press('Save variable'); await waitFor(() => expect(api.patch).toHaveBeenCalled());
    await userEvent.type(value(), '2'); await act(async () => held.go()); await wait();
    expect(value()).toHaveValue('debug2'); expect(screen.getByText('not saved')).toBeInTheDocument(); expect(screen.queryByText(/changed meanwhile/)).toBeNull();
  });
  test('a second variable opened while the first is being saved stays open', async () => {
    const held = heldSave(); open('variables'); await change('LOG_LEVEL', 'debug'); await press('Save variable'); await waitFor(() => expect(api.patch).toHaveBeenCalled());
    await change('MODE', 'b'); await act(async () => held.go()); await wait();
    expect(screen.getByRole('form', { name: 'Edit MODE' })).toBeInTheDocument(); expect(value()).toHaveValue('b'); expect(screen.getAllByText('not saved')).toHaveLength(1);
  });
  test('changed meanwhile, then typed back to the old value: it is still a change and still says so', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); v.unmount(); store([plain('LOG_LEVEL', 'warn')]);
    open('variables'); await screen.findByText(/changed meanwhile/); await retype('info'); expect(screen.getByText(/changed meanwhile/)).toBeInTheDocument(); expect(asks()).toBe(true);
    await retype('warn'); expect(asks()).toBe(false);
  });
  test('a plain variable deleted meanwhile comes back plain, not hidden as a secret', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); v.unmount(); store([plain('MODE', 'a')]);
    open('variables'); await screen.findByText(/deleted meanwhile/); await press('Save variable'); await waitFor(() => expect(sentEnv().at(-1)).toMatchObject({ name: 'LOG_LEVEL', kind: 'literal', value: 'debug' }));
  });
  test('the session has ended: the page goes to sign-in without a question, so no typed secret stays behind', async () => {
    open('variables'); await change('API_KEY', 'sk_typed'); expect(asks()).toBe(true); localStorage.removeItem('auth_user'); expect(asks()).toBe(false);
  });
  test('the save ends after another person signed in: nothing of the first comes back', async () => {
    const held = heldSave(); const v = open('variables'); await change('LOG_LEVEL', 'debug'); await press('Save variable'); await waitFor(() => expect(api.patch).toHaveBeenCalled()); v.unmount();
    act(() => useAuthStore.setState({ user: { id: '2', username: 'x', email: 'x', role: 'user' } } as never)); await act(async () => held.go()); await wait();
    expect(Object.values(useVariableDrafts.getState().typed).filter(Boolean)).toEqual([]);
  });
  test('Studio does not reload by itself over a change that is not saved, also from another tab', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); v.unmount(); expect(reloadWouldLoseWork()).toBe(true);
    open('variables'); await press('Cancel'); expect(reloadWouldLoseWork()).toBe(false);
  });
  test('halfway: the app is saved and the secret is not: the typed secret stays', async () => {
    vi.mocked(api.put).mockRejectedValue(new Error('no')); vi.mocked(api.post).mockRejectedValue(new Error('no'));
    const v = open('variables'); await change('API_KEY', 'sk_typed'); await press('Save variable'); await waitFor(() => expect(api.patch).toHaveBeenCalled()); await wait(); v.unmount();
    open('variables'); await screen.findByRole('form', { name: 'Edit API_KEY' }); expect(value()).toHaveValue('sk_typed');
  });
  test('the app itself is deleted: no question is left behind', async () => {
    const v = open('variables'); await change('LOG_LEVEL', 'debug'); v.unmount();
    vi.mocked(api.delete).mockResolvedValue({ data: { id: 'web', status: 'DELETING', acceptedAt: '2026-10-01T00:00:00Z' } } as never);
    const s = open('settings'); await userEvent.type(await screen.findByLabelText('Type web to confirm'), 'web'); delete plane.routes[APP];
    await press('Delete app'); await waitFor(() => expect(asks()).toBe(false), { timeout: 4000 }); s.unmount();
  });
  test('the app is deleted in a panel whose close is a new function on every draw: it ends', async () => {
    useVariableDrafts.getState().keep('p1/web/LOG_LEVEL', { name: 'LOG_LEVEL', value: 'debug', secret: false });
    vi.mocked(api.delete).mockResolvedValue({ data: { id: 'web', status: 'DELETING', acceptedAt: '2026-10-01T00:00:00Z' } } as never);
    let closed = 0;
    const Parent = () => { useVariableDrafts((state) => state.typed); return <AppPanel projectId="p1" appId="web" tab="settings" onTab={vi.fn()} onClose={() => { closed += 1; }} />; };
    renderTab(<Parent />); await userEvent.type(await screen.findByLabelText('Type web to confirm'), 'web'); delete plane.routes[APP];
    await press('Delete app'); await waitFor(() => expect(asks()).toBe(false), { timeout: 4000 }); await wait(300);
    expect(closed).toBeGreaterThan(0); expect(closed).toBeLessThan(20);
  });
  test('honest: two changes saved one after the other, each once', async () => {
    open('variables'); await change('LOG_LEVEL', 'debug'); await change('MODE', 'b'); await press('Save variable'); await waitFor(() => expect(screen.getAllByText('not saved')).toHaveLength(1));
    await press('Edit LOG_LEVEL'); await press('Save variable'); await waitFor(() => expect(screen.queryByText('not saved')).toBeNull());
    expect(sentEnv().slice(0, 2)).toMatchObject([{ value: 'debug' }, { value: 'b' }]); expect(api.patch).toHaveBeenCalledTimes(2);
  });
  test('honest: opened and nothing typed: nothing is kept, and Save still works', async () => {
    const v = open('variables'); await press('Edit LOG_LEVEL'); expect(asks()).toBe(false); await press('Save variable'); await waitFor(() => expect(api.patch).toHaveBeenCalledTimes(1)); await wait(); expect(screen.queryByRole('form', { name: 'Edit LOG_LEVEL' })).toBeNull(); v.unmount();
  });
});

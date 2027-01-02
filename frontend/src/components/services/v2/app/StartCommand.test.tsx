import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { renderApp, setupApi, world } from './appTabKit';
import * as start from '../add/startCommand';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
beforeEach(() => { setupApi(); });
const field = async () => within(await screen.findByRole('form', { name: 'App settings' })).getByLabelText(/Start command/);
const save = () => userEvent.click(screen.getByRole('button', { name: 'Save changes' }));
const sent = () => vi.mocked(api.patch).mock.calls[0]?.[1] as Record<string, unknown>;

describe('the start command of an app that exists', () => {
  test('is shown by that name and can be changed', async () => {
    world.app = { ...world.app, args: ['node', 'old.js'] };
    renderApp('settings');
    const f = await field();
    expect(f).toHaveValue('node old.js');
    expect(screen.queryByText('Arguments')).toBeNull();
    await userEvent.clear(f); await userEvent.type(f, 'node new.js --port 3000'); await save();
    await waitFor(() => expect(sent()).toMatchObject({ args: ['node', 'new.js', '--port', '3000'] }));
  });
  test('emptied: back to the image default', async () => {
    world.app = { ...world.app, args: ['node', 'old.js'] };
    renderApp('settings');
    await userEvent.clear(await field()); await save();
    await waitFor(() => expect(sent()).toMatchObject({ args: [] }));
  });
  test('left alone: another setting saved does not touch it', async () => {
    world.app = { ...world.app, args: ['sh', '-c', 'a && "b c"'] };
    renderApp('settings');
    const port = within(await screen.findByRole('form', { name: 'App settings' })).getByLabelText('Port the app listens on');
    await userEvent.clear(port); await userEvent.type(port, '9000'); await save();
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    expect(sent()).not.toHaveProperty('args');
  });
  test('an open quote is explained and nothing is sent', async () => {
    renderApp('settings');
    await userEvent.type(await field(), 'sh -c "x'); await save();
    expect(await screen.findByText('Close the quote in the start command.')).toBeInTheDocument();
    expect(api.patch).not.toHaveBeenCalled();
  });
  test('a viewer reads it and cannot change it', async () => {
    world.role = 'viewer'; world.app = { ...world.app, args: ['node', 'old.js'] };
    renderApp('settings');
    expect(await field()).toBeDisabled();
  });
  test('what is shown reads back as the same words', () => {
    const write = (start as unknown as { writeStartCommand: (a: string[]) => string }).writeStartCommand;
    for (const args of [['node', 's.js'], ['sh', '-c', 'echo "hi" && it\'s'], ["'"], ['"', "a'b\"c"], ['a\\b', '$(PORT)'], ['x '.repeat(500)]]) {
      expect(start.parseStartCommand(write(args))).toEqual({ args });
    }
  });
});

// A server that keeps what it is sent, as the real one does.
const keepWhatIsSent = () => vi.mocked(api.patch).mockImplementation((_url, body) => {
  world.app = { ...world.app, ...(body as object), version: (world.app.version as number) + 1 };
  return Promise.resolve({ data: world.app }) as never;
});

describe('saving the start command more than once, or not at all', () => {
  test('a wrong command saved, then the old one typed back: the server has the old one again', async () => {
    world.app = { ...world.app, args: ['node', 'good.js'] };
    keepWhatIsSent();
    renderApp('settings');
    const f = await field();
    await userEvent.clear(f); await userEvent.type(f, 'node bad.js'); await save();
    await screen.findByText(/Saved/);
    await userEvent.clear(f); await userEvent.type(f, 'node good.js'); await save();
    await waitFor(() => expect(api.patch).toHaveBeenCalledTimes(2));
    await screen.findByText(/Saved/);
    expect(world.app.args).toEqual(['node', 'good.js']);
  });
  test('Discard after a save shows what was saved', async () => {
    world.app = { ...world.app, args: ['node', 'good.js'] };
    keepWhatIsSent();
    renderApp('settings');
    const f = await field();
    await userEvent.clear(f); await userEvent.type(f, 'node new.js'); await save();
    await screen.findByText(/Saved/);
    await userEvent.click(screen.getByRole('button', { name: 'Discard' }));
    expect(f).toHaveValue('node new.js');
  });
  test('refused by the server (too long, or changed by somebody else): its reason is shown and the text stays', async () => {
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 400, data: { error: 'args are too long' } } });
    renderApp('settings');
    const f = await field();
    await userEvent.type(f, 'node s.js'); await save();
    expect(await screen.findByText(/args are too long/)).toBeInTheDocument();
    expect(f).toHaveValue('node s.js');
    expect(screen.queryByText(/Saved/)).toBeNull();
  });
  test('two fast clicks while the server has not answered: one change is sent', async () => {
    vi.mocked(api.patch).mockImplementation(() => new Promise(() => {}) as never);
    renderApp('settings');
    await userEvent.type(await field(), 'node s.js');
    await userEvent.dblClick(screen.getByRole('button', { name: 'Save changes' }));
    expect(api.patch).toHaveBeenCalledTimes(1);
  });
});

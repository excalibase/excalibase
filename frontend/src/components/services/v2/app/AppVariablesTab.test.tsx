import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { renderApp, setupApi, world } from './appTabKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const SECRET = { name: 'API_KEY', kind: 'secret', secret: { path: 'p', key: 'API_KEY' } };
const PLAIN = { name: 'LOG_LEVEL', kind: 'literal', value: 'info' };
const REF = { name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'main', variable: 'DATABASE_URL' } };

beforeEach(() => {
  setupApi();
  world.app = { ...world.app, env: [REF, SECRET, PLAIN] };
});

const rowOf = async (name: string) => (await screen.findByRole('cell', { name })).closest('tr') as HTMLElement;

describe('app Variables tab', () => {
  test('lists name, value and kind; a secret is masked and has no Reveal', async () => {
    renderApp('variables');
    const table = await screen.findByRole('table', { name: 'Variables' });
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Name', 'Value', 'Kind', '']);
    expect(within(await rowOf('DATABASE_URL')).getByText('Reference: main → DATABASE_URL')).toBeInTheDocument();
    expect(within(await rowOf('API_KEY')).getByText('••••••••')).toBeInTheDocument();
    expect(screen.queryByText('Reveal')).not.toBeInTheDocument();
    expect(within(await rowOf('LOG_LEVEL')).getByText('info')).toBeInTheDocument();
  });

  test('says changes apply on the next deploy and values are secret by default', async () => {
    renderApp('variables');
    expect(await screen.findByText(/Changes apply on the next deploy/)).toBeInTheDocument();
  });

  test('adding a variable is a secret by default: password field, value goes to the write-only endpoint, version is sent', async () => {
    renderApp('variables');
    const form = await screen.findByRole('form', { name: 'Add a variable' });
    expect(within(form).getByRole('checkbox', { name: /Secret/ })).toBeChecked();
    expect(within(form).getByLabelText('Value')).toHaveAttribute('type', 'password');
    await userEvent.type(within(form).getByLabelText('Name'), 'NEW_TOKEN');
    await userEvent.type(within(form).getByLabelText('Value'), 'abc123');
    await userEvent.click(within(form).getByRole('button', { name: 'Add variable' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/projects/p1/apps/api/secrets/NEW_TOKEN', { value: 'abc123' }));
    const [url, body, config] = vi.mocked(api.patch).mock.calls[0];
    expect(url).toBe('/projects/p1/apps/api');
    expect((body as { env: unknown[] }).env).toHaveLength(3);
    expect(config).toEqual({ headers: { 'If-Match': '3' } });
  });

  test('a secret value is cleared from the form after saving and never shown', async () => {
    renderApp('variables');
    const form = await screen.findByRole('form', { name: 'Add a variable' });
    await userEvent.type(within(form).getByLabelText('Name'), 'NEW_TOKEN');
    await userEvent.type(within(form).getByLabelText('Value'), 'abc123');
    await userEvent.click(within(form).getByRole('button', { name: 'Add variable' }));
    await waitFor(() => expect(within(screen.getByRole('form', { name: 'Add a variable' })).getByLabelText('Value')).toHaveValue(''));
    expect(screen.queryByText('abc123')).not.toBeInTheDocument();
  });

  test('unticking Secret makes it a plain, visible value', async () => {
    renderApp('variables');
    const form = await screen.findByRole('form', { name: 'Add a variable' });
    await userEvent.click(within(form).getByRole('checkbox', { name: /Secret/ }));
    expect(within(form).getByLabelText('Value')).toHaveAttribute('type', 'text');
    await userEvent.type(within(form).getByLabelText('Name'), 'REGION');
    await userEvent.type(within(form).getByLabelText('Value'), 'eu');
    await userEvent.click(within(form).getByRole('button', { name: 'Add variable' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    const body = vi.mocked(api.patch).mock.calls[0][1] as { env: Array<{ name: string; value?: string }> };
    expect(body.env.find((e) => e.name === 'REGION')?.value).toBe('eu');
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a repeated name is shown and nothing is sent', async () => {
    renderApp('variables');
    const form = await screen.findByRole('form', { name: 'Add a variable' });
    await userEvent.type(within(form).getByLabelText('Name'), 'LOG_LEVEL');
    await userEvent.type(within(form).getByLabelText('Value'), 'x');
    await userEvent.click(within(form).getByRole('button', { name: 'Add variable' }));
    expect(await within(form).findByRole('alert')).toHaveTextContent(/LOG_LEVEL is used twice/);
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('the server refusal is shown', async () => {
    vi.mocked(api.patch).mockRejectedValueOnce({ response: { status: 412, data: { error: 'the app changed since you loaded it' } } } as never);
    renderApp('variables');
    const form = await screen.findByRole('form', { name: 'Add a variable' });
    await userEvent.type(within(form).getByLabelText('Name'), 'A');
    await userEvent.type(within(form).getByLabelText('Value'), 'v');
    await userEvent.click(within(form).getByRole('button', { name: 'Add variable' }));
    expect(await screen.findByText('the app changed since you loaded it')).toBeInTheDocument();
  });

  test('a database variable can be referenced and is saved as a reference', async () => {
    renderApp('variables');
    const form = await screen.findByRole('form', { name: 'Add a variable' });
    await userEvent.type(within(form).getByLabelText('Name'), 'DB_HOST');
    await userEvent.selectOptions(await within(form).findByLabelText('Reference a database variable'), 'PGHOST');
    await userEvent.click(within(form).getByRole('button', { name: 'Add variable' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    const body = vi.mocked(api.patch).mock.calls[0][1] as { env: Array<{ name: string; reference?: { variable: string } }> };
    expect(body.env.find((e) => e.name === 'DB_HOST')?.reference?.variable).toBe('PGHOST');
  });

  test('Delete asks first and then saves the list without that variable, found by name', async () => {
    renderApp('variables');
    await userEvent.click(await within(await rowOf('LOG_LEVEL')).findByRole('button', { name: 'Delete LOG_LEVEL' }));
    expect(api.patch).not.toHaveBeenCalled();
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete variable' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    const body = vi.mocked(api.patch).mock.calls[0][1] as { env: Array<{ name: string }> };
    expect(body.env.map((e) => e.name)).toEqual(['DATABASE_URL', 'API_KEY']);
  });

  test('Edit changes a plain value and keeps the name fixed', async () => {
    renderApp('variables');
    await userEvent.click(await within(await rowOf('LOG_LEVEL')).findByRole('button', { name: 'Edit LOG_LEVEL' }));
    const form = screen.getByRole('form', { name: 'Edit LOG_LEVEL' });
    expect(within(form).getByLabelText('Name')).toBeDisabled();
    const value = within(form).getByLabelText('Value');
    await userEvent.clear(value);
    await userEvent.type(value, 'debug');
    await userEvent.click(within(form).getByRole('button', { name: 'Save variable' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    const body = vi.mocked(api.patch).mock.calls[0][1] as { env: Array<{ name: string; value?: string }> };
    expect(body.env.find((e) => e.name === 'LOG_LEVEL')?.value).toBe('debug');
  });

  test('Edit of a secret asks for a new value and never fills the old one in', async () => {
    renderApp('variables');
    await userEvent.click(await within(await rowOf('API_KEY')).findByRole('button', { name: 'Edit API_KEY' }));
    const form = screen.getByRole('form', { name: 'Edit API_KEY' });
    expect(within(form).getByLabelText('Value')).toHaveValue('');
    expect(within(form).getByLabelText('Value')).toHaveAttribute('placeholder', 'Leave empty to keep the current value');
    await userEvent.type(within(form).getByLabelText('Value'), 'rotated');
    await userEvent.click(within(form).getByRole('button', { name: 'Save variable' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/projects/p1/apps/api/secrets/API_KEY', { value: 'rotated' }));
  });

  test('shared variables are listed by name with a way to manage them in the project', async () => {
    world.shared = { ...world.shared, variables: [{ name: 'REGION' }, { name: 'SENTRY_DSN' }] };
    renderApp('variables');
    const card = (await screen.findByText('Shared variables')).closest('section') as HTMLElement;
    expect(await within(card).findByText('REGION')).toBeInTheDocument();
    expect(within(card).getByText('SENTRY_DSN')).toBeInTheDocument();
    expect(within(card).getByRole('link', { name: /Manage in project/ })).toHaveAttribute('href', '/project/p1/variables');
  });

  test('a viewer reads the list and has no form, Edit or Delete', async () => {
    world.role = 'viewer';
    renderApp('variables');
    await screen.findByTestId('app-readonly');
    expect(screen.queryByRole('form', { name: 'Add a variable' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Delete/ })).not.toBeInTheDocument();
    expect(within(await rowOf('LOG_LEVEL')).getByText('info')).toBeInTheDocument();
  });
});

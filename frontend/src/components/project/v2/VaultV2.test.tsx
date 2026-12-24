import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { VaultV2 } from './VaultV2';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';
import { plane, renderTab, resetPlane } from '../../services/v2/dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const LIST = '/provision/p1/secrets';
const PATH = 'projects/p1/credentials/app';

const signIn = (role: string) => useAuthStore.setState({ user: { username: 'u', role } as never });

beforeEach(() => {
  resetPlane();
  signIn('platform_operator');
  plane.routes['/vault/status'] = { initialized: true, sealed: false };
  plane.routes[LIST] = { paths: [PATH, 'projects/p1/credentials/readonly', 'pki/ca'] };
  plane.routes[`/vault/secrets/${PATH}`] = { username: 'app', password: 'hunter2-value' };
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
});

const open = async () => {
  renderTab(<VaultV2 />, '/project/p1');
  await screen.findByText(PATH);
};

describe('Vault page', () => {
  test('one h1, this project\'s secrets only, and the count', async () => {
    await open();
    expect(screen.getByRole('heading', { level: 1, name: 'Secrets' })).toBeInTheDocument();
    expect(screen.getByText('2 secrets')).toBeInTheDocument();
    expect(screen.queryByText('pki/ca')).not.toBeInTheDocument();
  });

  test('filters by path and says when nothing matches', async () => {
    await open();
    await userEvent.type(screen.getByLabelText('Filter secrets'), 'nothing-here');
    expect(screen.getByText('No secrets found.')).toBeInTheDocument();
  });

  test('reveal shows the values with the password masked, copy copies the real one', async () => {
    const write = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true });
    await open();
    await userEvent.click(screen.getByTestId('vault-reveal-projects-p1-credentials-app'));
    const values = await screen.findByTestId('vault-secret-values');
    expect(values).toHaveTextContent('app');
    expect(values).toHaveTextContent('••••••••');
    expect(values).not.toHaveTextContent('hunter2-value');
    await userEvent.click(within(values).getAllByRole('button', { name: 'Copy' })[1]);
    expect(write).toHaveBeenCalledWith('hunter2-value');
  });

  test('a project owner reads the names, with no reveal or delete, and is told why', async () => {
    signIn('user');
    renderTab(<VaultV2 />, '/project/p1');
    await screen.findByText('credentials/app');
    expect(screen.getByText('2 secrets')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: `Reveal ${PATH}` })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: `Delete ${PATH}` })).not.toBeInTheDocument();
    expect(screen.getByTestId('vault-names-only')).toHaveTextContent('Stored values are not shown');
  });

  test('a locked store tells a project owner what to do, without naming the product', async () => {
    signIn('user');
    plane.routes['/vault/status'] = { initialized: true, sealed: true };
    renderTab(<VaultV2 />, '/project/p1');
    expect(await screen.findByText('Secrets cannot be read right now')).toBeInTheDocument();
    expect(screen.getByTestId('vault-page')).toHaveTextContent('Try again in a few minutes.');
    expect(screen.getByTestId('vault-page')).not.toHaveTextContent(/vault/i);
    expect(screen.queryByTestId('vault-secrets-list')).not.toBeInTheDocument();
  });

  test('a locked store tells platform staff to unseal it', async () => {
    plane.routes['/vault/status'] = { initialized: true, sealed: true };
    renderTab(<VaultV2 />, '/project/p1');
    expect(await screen.findByText(/Unseal the vault/)).toBeInTheDocument();
  });

  test('a project owner reads a name, not the path the platform keeps it under', async () => {
    signIn('user');
    renderTab(<VaultV2 />, '/project/p1');
    expect(await screen.findByText('credentials/app')).toBeInTheDocument();
    expect(screen.queryByText(PATH)).not.toBeInTheDocument();
  });

  test('a failed list says why and can be retried', async () => {
    plane.failing.add(LIST);
    renderTab(<VaultV2 />, '/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    plane.failing.delete(LIST);
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByText(PATH)).toBeInTheDocument();
  });

  test('delete needs the secret name typed, then deletes that path', async () => {
    await open();
    await userEvent.click(screen.getByTestId('vault-delete-projects-p1-credentials-app'));
    const dialog = await screen.findByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Delete secret' });
    expect(confirm).toBeDisabled();
    await userEvent.type(within(dialog).getByRole('textbox'), 'app');
    await userEvent.click(confirm);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`/vault/secrets/${PATH}`));
  });

  test('a refused delete shows the reason after the dialog closes', async () => {
    vi.mocked(api.delete).mockRejectedValue({ response: { data: { error: 'Vault is read only' } } });
    await open();
    await userEvent.click(screen.getByTestId('vault-delete-projects-p1-credentials-app'));
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(within(dialog).getByRole('textbox'), 'app');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete secret' }));
    expect(await screen.findByTestId('vault-delete-error')).toHaveTextContent('Vault is read only');
  });
});

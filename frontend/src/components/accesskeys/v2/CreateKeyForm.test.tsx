import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { CreateKeyForm } from './CreateKeyForm';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function mount() {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { accesskeys: true } } };
    if (url === '/provision') return { data: [{ projectId: 'proj-1', projectName: 'storefront', orgId: 'org-mine' }] };
    if (url === '/orgs') return { data: [{ id: 'org-mine', name: 'Mine', slug: 'mine', tier: 'FREE', ownerId: 'u', role: 'viewer' }] };
    throw new Error(`unexpected GET ${url}`);
  }) as never);
  const props = { owner: 'dev', onCancel: vi.fn(), onBusy: vi.fn(), onCreated: vi.fn() };
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><CreateKeyForm {...props} /></QueryClientProvider>);
  return props;
}

describe('CreateKeyForm', () => {
  beforeEach(() => vi.clearAllMocks());

  test('a name is required before anything is sent', async () => {
    mount();
    await screen.findByRole('option', { name: 'storefront' });
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    expect(await screen.findByText(/give the key a name/i)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a named key is sent with its access, expiry and project, and handed on once made', async () => {
    const props = mount();
    vi.mocked(api.post).mockResolvedValue({ data: { token: 'EXCKA.s', accessKeyId: 'EXCKA', secretAccessKey: 's', prefix: 'EXCKA', name: 'ci' } } as never);
    await screen.findByRole('option', { name: 'storefront' });
    await userEvent.type(screen.getByLabelText('Key name'), 'ci');
    await userEvent.selectOptions(screen.getByLabelText('Project'), 'proj-1');
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(api.post).toHaveBeenCalledWith('/auth/tokens', expect.objectContaining({ name: 'ci', scopes: ['read'], expiresIn: '90d', projectId: 'proj-1' }));
  });

  test('Cancel leaves the form without sending', async () => {
    const props = mount();
    await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }));
    expect(props.onCancel).toHaveBeenCalled();
    expect(api.post).not.toHaveBeenCalled();
  });
});

import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { CreateKeyForm } from './CreateKeyForm';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

let projects: { projectId: string; projectName: string; orgId: string; status: string }[];
let client: QueryClient;

function mount() {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { accesskeys: true } } };
    if (url === '/provision') return { data: projects };
    if (url === '/orgs') return { data: [{ id: 'org-mine', name: 'Mine', slug: 'mine', tier: 'FREE', ownerId: 'u', role: 'viewer' }] };
    throw new Error(`unexpected GET ${url}`);
  }) as never);
  const props = { owner: 'dev', onCancel: vi.fn(), onBusy: vi.fn(), onCreated: vi.fn() };
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><CreateKeyForm {...props} /></QueryClientProvider>);
  return props;
}

describe('CreateKeyForm', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    projects = [{ projectId: 'proj-1', projectName: 'storefront', orgId: 'org-mine', status: 'ACTIVE' }];
  });

  test('a project being removed is not offered; one that can still be brought back is', async () => {
    projects.push({ ...projects[0], projectId: 'proj-2', projectName: 'removed', status: 'DELETING' }, { ...projects[0], projectId: 'proj-3', projectName: 'waiting', status: 'PENDING_DELETION' });
    mount();
    await screen.findByRole('option', { name: 'storefront' });
    expect(screen.getByRole('option', { name: 'waiting' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'removed' })).toBeNull();
  });

  test('a chosen project whose removal begins meanwhile makes no key, neither for it nor for every project', async () => {
    mount();
    await screen.findByRole('option', { name: 'storefront' });
    await userEvent.type(screen.getByLabelText('Key name'), 'ci');
    await userEvent.selectOptions(screen.getByLabelText('Project'), 'proj-1');
    projects = [{ ...projects[0], status: 'DELETING' }];
    await client.invalidateQueries();
    await waitFor(() => expect(screen.queryByRole('option', { name: 'storefront' })).toBeNull());
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/project you chose is no longer available/i);
    expect(api.post).not.toHaveBeenCalled();
  });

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

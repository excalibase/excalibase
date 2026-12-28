import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';
import { FunctionsPanel } from './FunctionsPanel';
import { DeployFunctionV2 } from '../../functions/v2/DeployFunctionV2';

// EXC-1385: a function whose stored record cannot be read is shown marked, can be deleted and deployed again.
vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const base = { projectId: 'p1', active: true, version: 3, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' };
const good = { ...base, id: 'good', name: 'Good', files: [{ path: 'index.ts', content: 'x' }] };
const bad = { ...base, id: 'bad', name: 'bad', files: [], active: false, broken: true };

let role = 'owner';

function route(url: string) {
  const ok = (data: unknown) => Promise.resolve({ data });
  if (url === '/orgs') return ok([{ id: 'org-1', name: 'Acme', role }]);
  if (url === '/config') return ok({ deploymentMode: 'cloud', features: {}, apiUrl: 'https://api.example.com/' });
  if (url === '/provision/p1') return ok({ projectId: 'p1', orgId: 'org-1' });
  if (url.endsWith('/functions')) return ok([bad, good]);
  if (url.endsWith('/runtime/status')) return ok({ status: 'healthy', healthy: true });
  if (url.endsWith('/secrets')) return ok([]);
  if (url.endsWith('/logs')) return ok({ logs: [] });
  return ok({ hosts: [] });
}

function mount(node: React.ReactNode, path = '/project/p1') {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}>
        <Routes><Route path="/project/:projectId/*" element={node} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}
const panel = () => mount(<FunctionsPanel projectId="p1" tab="functions" onTab={vi.fn()} onClose={vi.fn()} />);

beforeEach(() => {
  vi.clearAllMocks();
  role = 'owner';
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'user' } } as never);
  vi.mocked(api.get).mockImplementation(route as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.post).mockResolvedValue({ data: { ...good, id: 'bad', name: 'bad' } } as never);
});

describe('a function whose record cannot be read', () => {
  const rowOf = async (name: string) => (await screen.findByRole('button', { name })).closest('tr') as HTMLElement;

  test('is listed marked beside the others', async () => {
    panel();
    expect(within(await rowOf('bad')).getByText('Cannot be read')).toBeInTheDocument();
    expect(within(await rowOf('bad')).queryByText(/0 files/)).not.toBeInTheDocument();
    expect(within(await rowOf('Good')).getByText('Ready')).toBeInTheDocument();
  });

  test('offers delete and deploy again, and no test call', async () => {
    panel();
    expect(await screen.findByText(/stored record cannot be read/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Invoke' })).not.toBeInTheDocument();
    expect(screen.queryByText('Invoke URL')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Deploy it again' })).toHaveAttribute('href', '/project/p1/edge-functions');
    await userEvent.click(screen.getByRole('button', { name: 'Delete function' }));
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(within(dialog).getByRole('textbox'), 'bad');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/functions/bad'));
  });

  test('a viewer is told, and offered neither delete nor deploy', async () => {
    role = 'viewer';
    panel();
    expect(await screen.findByText(/stored record cannot be read/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete function' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Deploy it again' })).not.toBeInTheDocument();
  });

  test('is deployed again from the deploy page, under its id, with code the person writes', async () => {
    mount(<DeployFunctionV2 />, '/project/p1/edge-functions');
    await userEvent.click(await screen.findByRole('button', { name: 'Edit bad' }));
    expect(screen.getByText(/its code cannot be read/i)).toBeInTheDocument();
    expect(screen.getByLabelText('ID (slug)')).toHaveValue('bad');
    // Nothing is deployed that the person did not write.
    const redeploy = screen.getByTestId('submit-fn-btn');
    expect(redeploy).toBeDisabled();
    await userEvent.type(screen.getByLabelText('File content'), 'export default 1');
    await userEvent.click(redeploy);
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/p1/functions',
      { id: 'bad', name: 'bad', files: [{ path: 'index.ts', content: 'export default 1' }] }));
  });
});

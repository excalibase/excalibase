import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectContainerPage } from './ProjectContainerPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { useHeldSecret } from '../stores/held-secret';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const SECRET = 'S3cret-owner-pw';
const container = { id: 'prj-1', orgId: 'o1', name: 'shop', status: 'ACTIVE', namespace: 'o1-prj-1', createdAt: '2026-12-01T00:00:00Z', services: [{ kind: 'database', id: 'db-1', name: 'main', status: 'ACTIVE' }] };
const refusal = (message: string) => Object.assign(new Error('x'), { isAxiosError: true, response: { status: 500, data: { error: message } } });

let listing: () => Promise<unknown>;

function install() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { projectcontainers: true } } } as never);
    if (url === '/projects') return listing() as never;
    if (url === '/provision') return Promise.resolve({ data: [] } as never);
    if (url === '/projects/db-1/apps/') return Promise.resolve({ data: [] } as never);
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Org', slug: 'o', ownerId: 'u9', tier: 'FREE', role: 'owner' }] } as never);
    if (url.includes('catalog')) return Promise.resolve({ data: { majors: [{ major: '17', available: true, documentDb: false }] } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderPage() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/projects/prj-1']}>
        <Routes><Route path="/projects/:projectId" element={<ProjectContainerPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('ProjectContainerPage on the canvas', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useHeldSecret.setState({ holders: [] });
    useAuthStore.setState({ user: { id: 'u1', role: 'user' } } as never);
    listing = () => Promise.resolve({ data: [container] });
    install();
  });

  test('the project name is the page h1, with a link back to the projects', async () => {
    renderPage();
    expect(await screen.findByRole('heading', { level: 1, name: 'shop' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /Projects/ })).toHaveAttribute('href', '/instances');
  });

  test('loading is an announced status', async () => {
    listing = () => new Promise(() => undefined);
    renderPage();
    expect(await screen.findByRole('status', { name: 'Loading' })).toBeInTheDocument();
  });

  test('a failed read says why and Try again reads again', async () => {
    let fail = true;
    listing = () => (fail ? Promise.reject(refusal('control plane is down')) : Promise.resolve({ data: [container] }));
    renderPage();
    expect(await screen.findByRole('alert')).toHaveTextContent('control plane is down');
    fail = false;
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByRole('heading', { level: 1, name: 'shop' })).toBeInTheDocument();
  });

  test('the new database password is held from the click: while the request is out and while it is shown', async () => {
    let answer: (value: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { answer = resolve; }) as never);
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /Add database/ }));
    fireEvent.click(await screen.findByTestId('pg-version-17'));
    fireEvent.change(await screen.findByTestId('add-database-name'), { target: { value: 'ledger' } });
    await waitFor(() => expect(screen.getByTestId('add-database-submit')).not.toBeDisabled());
    fireEvent.click(screen.getByTestId('add-database-submit'));
    await waitFor(() => expect(useHeldSecret.getState().holders).toContain('db-password'));
    answer({ data: { projectId: 'db-2', status: 'PROVISIONING', password: SECRET } });
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(SECRET);
    expect(useHeldSecret.getState().holders).toContain('db-password');
    fireEvent.click(await screen.findByRole('button', { name: /saved/i }));
    fireEvent.click(screen.getByRole('button', { name: 'Close anyway' }));
    await waitFor(() => expect(useHeldSecret.getState().holders).not.toContain('db-password'));
  });
});

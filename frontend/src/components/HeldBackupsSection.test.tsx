import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HeldBackupsSection } from './HeldBackupsSection';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

const backup = {
  id: 'bk-1', projectId: 'prj-1', projectName: 'shop', kind: 'valkey', serviceId: 'vk-1', type: 'full', status: 'COMPLETED',
  sizeBytes: 1536, takenAt: '2026-12-01T10:00:00Z', deletedAt: '2026-12-05T10:00:00Z', retainedUntil: '2026-12-19T10:00:00Z',
};

function mockApi(features: Record<string, boolean>, held: unknown, fail = false) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features } } as never);
    if (url === '/orgs/o1/retained-backups') return fail ? Promise.reject(new Error('boom')) : Promise.resolve({ data: { backups: held, retentionDays: 14 } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><HeldBackupsSection orgId="o1" /></QueryClientProvider>);
}

describe('HeldBackupsSection', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists what is held, read-only', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    renderSection();
    expect(await screen.findByText('shop')).toBeInTheDocument();
    expect(screen.getByText('valkey vk-1')).toBeInTheDocument();
    expect(screen.getByText('1.5 KiB')).toBeInTheDocument();
    expect(screen.getByText(new Date(backup.retainedUntil).toLocaleDateString())).toBeInTheDocument();
    expect(screen.getByText(/Held for 14 days/)).toBeInTheDocument();
    expect(screen.queryByRole('button')).toBeNull();
  });

  test('says Loading until the list arrives, and takes the period from the server', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { projectcontainers: true } } } as never);
      return new Promise((resolve) => setTimeout(() => resolve({ data: { backups: [backup], retentionDays: 30 } } as never), 30));
    });
    renderSection();
    expect(await screen.findByText('Loading…')).toBeInTheDocument();
    expect(await screen.findByText(/Held for 30 days/)).toBeInTheDocument();
    expect(screen.queryByText('Loading…')).toBeNull();
  });

  test('says so when nothing is kept', async () => {
    mockApi({ projectcontainers: true }, []);
    renderSection();
    expect(await screen.findByText('No backups are being kept.')).toBeInTheDocument();
  });

  test('shows an error, not an empty list, when the read fails', async () => {
    mockApi({ projectcontainers: true }, [], true);
    renderSection();
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded');
    expect(screen.queryByText('No backups are being kept.')).toBeNull();
  });

  test('is absent, and reads nothing, while project containers are off', async () => {
    mockApi({}, [backup]);
    const { container } = renderSection();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(container).toBeEmptyDOMElement();
    expect(api.get).not.toHaveBeenCalledWith('/orgs/o1/retained-backups');
  });
});

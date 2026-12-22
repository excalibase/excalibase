import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { StorageV2 } from './StorageV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn(), put: vi.fn() } }));
vi.mock('../S3AccessPanel', () => ({ S3AccessPanel: () => <div data-testid="s3-panel" /> }));
vi.mock('../BucketAccessPanel', () => ({ BucketAccessPanel: () => <div data-testid="access-panel" /> }));

const BUCKETS = [
  { id: 'b1', projectId: 'p1', name: 'avatars', public: true, createdAt: '', updatedAt: '' },
  { id: 'b2', projectId: 'p1', name: 'private-docs', public: false, createdAt: '', updatedAt: '' },
];
const OBJECTS = { objects: [{ id: 'o1', bucketId: 'b1', key: 'cat.png', size: 2048, mimeType: 'image/png', createdAt: '2026-11-01T00:00:00Z', updatedAt: '' }] };

interface World { role?: string; buckets?: unknown; objects?: unknown; features?: Record<string, boolean> }

function renderPage({ role = 'developer', buckets = BUCKETS, objects = OBJECTS, features = {} }: World = {}, initialBucket?: string) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features } });
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1' } });
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Acme', role }] });
    if (url === '/projects/p1/storage/buckets') {
      return buckets === 'fail' ? Promise.reject({ response: { status: 502, data: { error: 'storage is down' } } }) : Promise.resolve({ data: buckets });
    }
    if (url.endsWith('/objects')) {
      return objects === 'fail' ? Promise.reject({ response: { status: 500, data: { error: 'listing failed' } } }) : Promise.resolve({ data: objects });
    }
    if (url.includes('/download-url/')) return Promise.resolve({ data: { url: 'https://files.example/cat.png', public: true } });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/storage']}>
        <Routes><Route path="/project/:projectId/storage" element={<StorageV2 initialBucket={initialBucket} />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('StorageV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists buckets and opens the first one with its files', async () => {
    renderPage();
    expect(screen.getByRole('heading', { level: 1, name: 'Storage' })).toBeInTheDocument();
    const list = await screen.findByRole('list', { name: 'Buckets' });
    expect(within(list).getAllByRole('button')).toHaveLength(2);
    expect(await screen.findByText('cat.png')).toBeInTheDocument();
    expect(screen.getByText('2.0 KB')).toBeInTheDocument();
    expect(within(list).getByRole('button', { name: /avatars/ })).toHaveAttribute('aria-current', 'true');
  });

  test('an initial bucket is opened instead of the first', async () => {
    renderPage({}, 'private-docs');
    expect(await screen.findByRole('heading', { level: 2, name: 'private-docs' })).toBeInTheDocument();
  });

  test('a bucket list that fails shows the reason', async () => {
    renderPage({ buckets: 'fail' });
    expect(await screen.findByRole('alert')).toHaveTextContent('storage is down');
  });

  test('a file list that fails shows the reason', async () => {
    renderPage({ objects: 'fail' });
    expect(await screen.findByText(/listing failed/)).toBeInTheDocument();
  });

  test('no buckets points at creating one', async () => {
    renderPage({ buckets: [] });
    expect(await screen.findByText(/No buckets yet/)).toBeInTheDocument();
  });

  test('a new bucket name is checked before anything is sent', async () => {
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'New bucket' }));
    await userEvent.type(screen.getByLabelText('Bucket name'), 'Bad_Name');
    await userEvent.click(screen.getByRole('button', { name: 'Create bucket' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/lowercase/);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('creating a bucket sends it and shows a refusal', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'bucket name taken' } } });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'New bucket' }));
    await userEvent.type(screen.getByLabelText('Bucket name'), 'photos');
    await userEvent.click(screen.getByRole('button', { name: 'Create bucket' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('bucket name taken');
    expect(api.post).toHaveBeenCalledWith('/projects/p1/storage/buckets', { name: 'photos', public: false });
  });

  test('deleting a file asks first, then deletes', async () => {
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Delete cat.png' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete file' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/storage/buckets/avatars/objects/cat.png'));
  });

  test('a refused delete shows the reason', async () => {
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 403, data: { error: 'object is locked' } } });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Delete cat.png' }));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete file' }));
    expect(await screen.findByText(/object is locked/)).toBeInTheDocument();
  });

  test('a download that cannot start shows the reason', async () => {
    renderPage();
    vi.mocked(api.get).mockImplementation(((url: string) => {
      if (url.includes('/download-url/')) return Promise.reject({ response: { status: 500, data: { error: 'signing failed' } } });
      if (url === '/projects/p1/storage/buckets') return Promise.resolve({ data: BUCKETS });
      if (url.endsWith('/objects')) return Promise.resolve({ data: OBJECTS });
      return Promise.resolve({ data: [] });
    }) as never);
    await userEvent.click(await screen.findByRole('button', { name: 'Download cat.png' }));
    expect(await screen.findByText(/signing failed/)).toBeInTheDocument();
  });

  test('a viewer can browse but not change anything', async () => {
    renderPage({ role: 'viewer' });
    await screen.findByText('cat.png');
    await waitFor(() => expect(screen.getByTestId('storage-readonly')).toHaveTextContent(/Viewer/));
    expect(screen.queryByRole('button', { name: /New bucket|Upload|Delete/ })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Download cat.png' })).toBeInTheDocument();
  });

  test('a developer sees no read-only note', async () => {
    renderPage({ role: 'developer' });
    await screen.findByRole('button', { name: 'Upload' });
    expect(screen.queryByTestId('storage-readonly')).not.toBeInTheDocument();
  });

  test('S3 access is not offered while the install does not report it (EXC-1075)', async () => {
    renderPage({ features: { s3: false } });
    // The files only list once the config has answered, so the absence below is checked after it.
    expect(await screen.findByRole('button', { name: 'Download cat.png' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'S3 access' })).not.toBeInTheDocument();
  });

  test('S3 access appears only when the install offers it', async () => {
    renderPage({ features: { s3: true } });
    await userEvent.click(await screen.findByRole('button', { name: 'S3 access' }));
    expect(screen.getByTestId('s3-panel')).toBeInTheDocument();
  });


  test('names are shown as text, never as markup', async () => {
    const hostile = '<img src=x onerror=alert(1)>';
    const { container } = renderPage({
      buckets: [{ id: 'b1', projectId: 'p1', name: `${hostile}bucket`, public: false, createdAt: '', updatedAt: '' }],
      objects: { objects: [{ id: 'o1', bucketId: 'b1', key: `${hostile}.png`, size: 1, createdAt: '2026-11-01T00:00:00Z', updatedAt: '' }] },
    });
    expect(await screen.findByText(`${hostile}.png`)).toBeInTheDocument();
    expect(screen.getAllByText(`${hostile}bucket`).length).toBeGreaterThan(0);
    expect(container.querySelector('img')).toBeNull();
    expect(screen.getByRole('button', { name: `Delete ${hostile}.png` })).toBeInTheDocument();
  });

  test('an initial bucket that does not exist is said so, and the others stay listed', async () => {
    renderPage({}, 'ghost');
    expect(await screen.findByRole('status')).toHaveTextContent('The bucket "ghost" does not exist');
    expect(screen.getByRole('button', { name: /avatars/ })).toBeInTheDocument();
  });
});

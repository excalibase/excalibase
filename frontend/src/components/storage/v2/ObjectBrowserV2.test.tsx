import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ObjectBrowserV2, formatBytes } from './ObjectBrowserV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));
vi.mock('../BucketAccessPanel', () => ({ BucketAccessPanel: () => <div data-testid="access-panel" /> }));

const BUCKET = { id: 'b1', projectId: 'p1', name: 'photos', public: false, createdAt: '', updatedAt: '' };

function renderBrowser(canWrite = true, features: Record<string, boolean> = {}) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features } });
    return Promise.resolve({ data: { objects: [] } });
  }) as never);
  const onBucketDeleted = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(<QueryClientProvider client={client}><ObjectBrowserV2 projectId="p1" bucket={BUCKET} canWrite={canWrite} onBucketDeleted={onBucketDeleted} /></QueryClientProvider>);
  return { onBucketDeleted };
}

describe('formatBytes', () => {
  test.each([[512, '512 B'], [2048, '2.0 KB'], [5 * 1024 * 1024, '5.0 MB'], [3 * 1024 ** 3, '3.00 GB']])('%i is %s', (bytes, text) => {
    expect(formatBytes(bytes)).toBe(text);
  });
});

describe('ObjectBrowserV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('an empty private bucket says so and invites an upload', async () => {
    renderBrowser();
    expect(await screen.findByText(/No files yet. Choose Upload/)).toBeInTheDocument();
    expect(screen.getByText(/Private/)).toBeInTheDocument();
  });

  test('a failed upload is shown inline, naming the file and the step', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 403, data: { error: 'quota reached' } } });
    renderBrowser();
    await userEvent.upload(screen.getByLabelText('Choose files to upload'), new File(['x'], 'cat.png', { type: 'image/png' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/Upload of cat\.png failed/);
    expect(api.post).toHaveBeenCalledWith('/projects/p1/storage/buckets/photos/upload-url', expect.objectContaining({ key: 'cat.png' }));
  });

  test('deleting the bucket needs its name typed, then reports it gone', async () => {
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
    const { onBucketDeleted } = renderBrowser();
    await userEvent.click(screen.getByRole('button', { name: 'Delete bucket' }));
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(dialog.querySelector('input') as HTMLInputElement, 'photos');
    await userEvent.click(screen.getAllByRole('button', { name: 'Delete bucket' }).at(-1) as HTMLElement);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/storage/buckets/photos'));
    await waitFor(() => expect(onBucketDeleted).toHaveBeenCalled());
  });

  test('a refused bucket delete shows the reason and keeps the bucket', async () => {
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 409, data: { error: 'bucket in use' } } });
    const { onBucketDeleted } = renderBrowser();
    await userEvent.click(screen.getByRole('button', { name: 'Delete bucket' }));
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(dialog.querySelector('input') as HTMLInputElement, 'photos');
    await userEvent.click(screen.getAllByRole('button', { name: 'Delete bucket' }).at(-1) as HTMLElement);
    expect(await screen.findByText(/bucket in use/)).toBeInTheDocument();
    expect(onBucketDeleted).not.toHaveBeenCalled();
  });

  test('app access shows only when the install offers it', async () => {
    renderBrowser(true, { appstorage: true });
    await userEvent.click(await screen.findByRole('button', { name: 'App access' }));
    expect(screen.getByTestId('access-panel')).toBeInTheDocument();
  });

  test('a reader gets no upload, access or delete controls', async () => {
    renderBrowser(false, { appstorage: true });
    await screen.findByText('No files yet.');
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });
});

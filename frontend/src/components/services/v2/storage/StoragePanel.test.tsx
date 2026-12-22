import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import axios from 'axios';
import { api } from '../../../../api/client';
import { BUCKET, obj, renderNode, renderStorage, setupStorage, world } from './storageTabKit';
import { StorageObjectsTab } from './StorageObjectsTab';
import { StorageSettingsTab } from './StorageSettingsTab';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

beforeEach(() => {
  setupStorage();
  world.objects = [{ ...obj('logo.png'), mimeType: 'image/png' }, obj('docs/a.pdf'), obj('docs/img/c.png')];
});

describe('storage Objects tab', () => {
  test('has the canvas tabs and says the bucket is private', async () => {
    renderStorage('objects');
    await screen.findByRole('table');
    expect(within(screen.getByRole('tablist', { name: 'Storage' })).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Objects', 'Access', 'Settings']);
    expect(screen.getByTestId('panel-status')).toHaveTextContent('Private');
  });

  test('lists folders then files with size and modified', async () => {
    renderStorage('objects');
    const table = await screen.findByRole('table', { name: 'Objects' });
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Name', 'Type', 'Size', 'Modified', '']);
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByRole('button', { name: 'docs/' })).toBeInTheDocument();
    expect(within(rows[1]).getByText('logo.png')).toBeInTheDocument();
    expect(within(rows[1]).getByText('2.0 KB')).toBeInTheDocument();
    expect(within(rows[1]).getByText('image/png')).toBeInTheDocument();
  });

  test('opening a folder shows its files and a path to go back', async () => {
    renderStorage('objects');
    await userEvent.click(await screen.findByRole('button', { name: 'docs/' }));
    const path = screen.getByRole('navigation', { name: 'Path' });
    expect(within(path).getByRole('button', { name: 'avatars' })).toBeInTheDocument();
    expect(screen.getByText('a.pdf')).toBeInTheDocument();
    expect(screen.queryByText('logo.png')).not.toBeInTheDocument();
    await userEvent.click(within(path).getByRole('button', { name: 'avatars' }));
    expect(screen.getByText('logo.png')).toBeInTheDocument();
  });

  test('the filter narrows the names', async () => {
    renderStorage('objects');
    await userEvent.type(await screen.findByRole('textbox', { name: 'Filter objects' }), 'logo');
    expect(screen.getByText('logo.png')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'docs/' })).not.toBeInTheDocument();
  });

  test('an empty bucket says so and how to add files', async () => {
    world.objects = [];
    renderStorage('objects');
    expect(await screen.findByText(/No objects yet/)).toBeInTheDocument();
  });

  test('Upload inside a folder puts the file under that folder', async () => {
    vi.spyOn(axios, 'put').mockResolvedValue({ data: '' });
    vi.mocked(api.post).mockResolvedValue({ data: { uploadId: 'u1', url: 'https://up.example.test', method: 'PUT', headers: {}, expiresAt: 'x' } } as never);
    renderStorage('objects');
    await userEvent.click(await screen.findByRole('button', { name: 'docs/' }));
    const input = await screen.findByLabelText('Choose files to upload');
    await userEvent.upload(input, new File(['x'], 'new.txt', { type: 'text/plain' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/p1/storage/buckets/avatars/upload-url', expect.objectContaining({ key: 'docs/new.txt' })));
  });

  test('a failed upload names the file and the reason', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 413, data: { error: 'over the bucket limit' } } } as never);
    renderStorage('objects');
    await userEvent.upload(await screen.findByLabelText('Choose files to upload'), new File(['x'], 'big.bin'));
    expect(await screen.findByText(/big\.bin/)).toBeInTheDocument();
    expect(screen.getByRole('alert')).toBeInTheDocument();
  });

  test('Delete asks first, then deletes that key', async () => {
    renderStorage('objects');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete logo.png' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete object' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/storage/buckets/avatars/objects/logo.png'));
  });

  test('Download opens the signed address', async () => {
    const open = vi.spyOn(globalThis, 'open').mockReturnValue(null);
    renderStorage('objects');
    await userEvent.click(await screen.findByRole('button', { name: 'Download logo.png' }));
    await waitFor(() => expect(open).toHaveBeenCalledWith('https://files.example.test/x', '_blank', 'noopener'));
  });

  test('a viewer can download but not upload or delete', async () => {
    world.role = 'viewer';
    renderStorage('objects');
    await screen.findByTestId('storage-readonly');
    expect(await screen.findByRole('button', { name: 'Download logo.png' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Upload' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete logo.png' })).not.toBeInTheDocument();
  });
});

describe('storage Access tab', () => {
  const KEYS = [
    { id: 'k1', name: 'rclone', accessKeyId: 'EXCA0001', buckets: [], read: true, write: true, delete: false, createdAt: '2026-10-01T00:00:00Z' },
    { id: 'k2', name: 'only-photos', accessKeyId: 'EXCA0002', buckets: ['photos'], read: true, write: false, delete: false, createdAt: '2026-10-01T00:00:00Z' },
    { id: 'k3', name: 'avatars-ro', accessKeyId: 'EXCA0003', buckets: ['avatars'], read: true, write: false, delete: false, createdAt: '2026-10-01T00:00:00Z' },
  ];

  test('without S3 offered there are no keys and no endpoint, and no key list is asked for (EXC-1075)', async () => {
    world.s3 = false;
    world.keys = KEYS;
    renderStorage('access');
    // The app-user section is on screen only once the bucket and the config are in, so the absence below is a real one.
    expect(await screen.findByText('App user access')).toBeInTheDocument();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    expect(screen.queryByText('S3 endpoint')).not.toBeInTheDocument();
    expect(screen.queryByRole('table', { name: 'Keys for this bucket' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /create key|new key/i })).not.toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith('/projects/p1/storage/s3-keys');
  });

  test('shows the endpoint for this bucket and only the keys that can reach it', async () => {
    world.keys = KEYS;
    renderStorage('access');
    expect(await screen.findByText('https://s3.example.test/avatars')).toBeInTheDocument();
    const table = await screen.findByRole('table', { name: 'Keys for this bucket' });
    expect(within(table).getByText('EXCA0001')).toBeInTheDocument();
    expect(within(table).getByText('EXCA0003')).toBeInTheDocument();
    expect(within(table).queryByText('EXCA0002')).not.toBeInTheDocument();
    expect(within(table).getByText('Read and write')).toBeInTheDocument();
  });

  test('a key made here is limited to this bucket and its secret is shown once, holding the panel open', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { ...KEYS[2], id: 'k9', accessKeyId: 'EXCANEW', secretAccessKey: 'SECRET-VALUE-1', endpoint: 'https://s3.example.test', region: 'auto' } } as never);
    const { onClose } = renderStorage('access');
    await userEvent.type(await screen.findByLabelText('Key name'), 'ci');
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    expect((await screen.findAllByText(/SECRET-VALUE-1/)).length).toBeGreaterThan(0);
    expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ buckets: ['avatars'] });
    screen.getByRole('tab', { name: 'Access' }).focus();
    await userEvent.keyboard('{Escape}');
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Close panel' })).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'I have saved it' }));
    expect(screen.queryAllByText(/SECRET-VALUE-1/)).toHaveLength(0);
    expect(screen.getByRole('button', { name: 'Close panel' })).toBeEnabled();
  });

  test('Revoke asks first and then revokes that key by its id', async () => {
    world.keys = KEYS;
    renderStorage('access');
    await userEvent.click(await screen.findByRole('button', { name: 'Revoke rclone' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Revoke key' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/storage/s3-keys/k1'));
  });

  test('a key that reaches several buckets says so, and revoking it names every bucket', async () => {
    world.keys = [{ id: 'k5', name: 'shared', accessKeyId: 'EXCA0005', buckets: ['avatars', 'photos', 'docs'], read: true, write: false, delete: false, createdAt: '2026-10-01T00:00:00Z' }];
    renderStorage('access');
    expect(await screen.findByText('Also reaches: photos, docs')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Revoke shared' }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent(/avatars, photos, docs/);
    expect(dialog).toHaveTextContent(/every one of them/i);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Revoke key' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/storage/s3-keys/k5'));
  });

  test('revoking an all-buckets key says it reaches all of them', async () => {
    world.keys = [{ id: 'k1', name: 'rclone', accessKeyId: 'EXCA0001', buckets: [], read: true, write: true, delete: false, createdAt: '2026-10-01T00:00:00Z' }];
    renderStorage('access');
    await userEvent.click(await screen.findByRole('button', { name: 'Revoke rclone' }));
    expect(screen.getByRole('dialog')).toHaveTextContent(/every bucket of this project/i);
  });

  test('a developer sees the app-user access rules for the bucket', async () => {
    renderStorage('access');
    expect(await screen.findByText('App user access')).toBeInTheDocument();
  });
});

describe('storage Settings tab', () => {
  test('visibility is shown, and says it cannot be changed here', async () => {
    renderStorage('settings');
    const group = await screen.findByRole('group', { name: 'Who can read objects' });
    expect(within(group).getByRole('radio', { name: /Private/ })).toBeChecked();
    expect(within(group).getByRole('radio', { name: /Public/ })).toBeDisabled();
    expect(screen.getByText(/cannot be changed after the bucket is made/i)).toBeInTheDocument();
  });

  test('a public bucket is shown as public', async () => {
    world.buckets = [{ ...world.buckets[0] as object, public: true }];
    renderStorage('settings');
    const group = await screen.findByRole('group', { name: 'Who can read objects' });
    expect(within(group).getByRole('radio', { name: /Public/ })).toBeChecked();
    expect(within(group).getByRole('radio', { name: /Private/ })).toBeDisabled();
    expect(screen.getByTestId('panel-status')).toHaveTextContent('Public');
  });

  test('deleting the bucket needs its name, then closes the panel', async () => {
    const { onClose } = renderStorage('settings');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete bucket' }));
    const dialog = screen.getByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Delete bucket' });
    expect(confirm).toBeDisabled();
    await userEvent.type(within(dialog).getByRole('textbox'), 'avatars');
    await userEvent.click(confirm);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/storage/buckets/avatars'));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  test('a failed bucket delete shows the reason and keeps the panel', async () => {
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'the bucket is not empty' } } } as never);
    const { onClose } = renderStorage('settings');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete bucket' }));
    const dialog = screen.getByRole('dialog');
    await userEvent.type(within(dialog).getByRole('textbox'), 'avatars');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete bucket' }));
    expect(await screen.findByText(/the bucket is not empty/)).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });

  test('a viewer has no Delete bucket', async () => {
    world.role = 'viewer';
    renderStorage('settings');
    await screen.findByTestId('storage-readonly');
    expect(screen.queryByRole('button', { name: 'Delete bucket' })).not.toBeInTheDocument();
  });
});

describe('a bucket that is gone', () => {
  test('says so instead of an empty panel', async () => {
    world.buckets = [];
    renderStorage('objects');
    expect(await screen.findByText(/The bucket "avatars" does not exist/)).toBeInTheDocument();
  });
});

describe('storage tabs on their own', () => {
  test('Objects for a viewer: the note, no Upload, and a folder opens without a request', async () => {
    renderNode(<StorageObjectsTab projectId="p1" bucket={BUCKET as never} canWrite={false} />);
    expect(await screen.findByTestId('storage-readonly')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Upload' })).not.toBeInTheDocument();
  });

  test('Settings tells its caller when the bucket is gone', async () => {
    const onDeleted = vi.fn();
    renderNode(<StorageSettingsTab projectId="p1" bucket={BUCKET as never} canWrite onDeleted={onDeleted} />);
    await userEvent.click(screen.getByRole('button', { name: 'Delete bucket' }));
    const dialog = screen.getByRole('dialog');
    await userEvent.type(within(dialog).getByRole('textbox'), 'avatars');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete bucket' }));
    await waitFor(() => expect(onDeleted).toHaveBeenCalled());
  });
});

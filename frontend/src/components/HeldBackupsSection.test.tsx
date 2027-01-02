import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HeldBackupsSection } from './HeldBackupsSection';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const backup = {
  id: 'bk-1', projectId: 'prj-1', projectName: 'shop', kind: 'valkey', serviceId: 'vk-1', type: 'full', status: 'COMPLETED',
  sizeBytes: 1536, takenAt: '2026-12-01T10:00:00Z', deletedAt: '2026-12-05T10:00:00Z', retainedUntil: '2026-12-19T10:00:00Z',
  restorable: true, downloadable: true,
};
const notRestorable = { ...backup, id: 'bk-2', type: 'pg_basebackup', restorable: false, downloadable: true };
const RESTORE_URL = '/orgs/o1/retained-backups/bk-1/restore';
const LINK_URL = '/orgs/o1/retained-backups/bk-1/download-link';

function mockApi(features: Record<string, boolean>, held: unknown, fail = false) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features } } as never);
    if (url === '/orgs/o1/retained-backups') return fail ? Promise.reject(new Error('boom')) : Promise.resolve({ data: { backups: held, retentionDays: 13 } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><HeldBackupsSection orgId="o1" /></QueryClientProvider>);
}

describe('HeldBackupsSection', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says kind, type and status in words, not as the server codes them', async () => {
    mockApi({ projectcontainers: true }, [{ ...backup, kind: 'storage', serviceId: 'b1', type: 'bucket_files' }]);
    renderSection();
    const row = await screen.findByTestId('held-backup');
    expect(row).toHaveTextContent('files b1');
    expect(row).toHaveTextContent('stored files');
    expect(row).toHaveTextContent('Complete');
    expect(row).not.toHaveTextContent(/bucket_files|COMPLETED/);
  });

  test('lists what is held', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    renderSection();
    expect(await screen.findByText('shop')).toBeInTheDocument();
    expect(screen.getByText('valkey vk-1')).toBeInTheDocument();
    expect(screen.getByText('1.5 KiB')).toBeInTheDocument();
    expect(screen.getByText(new Date(backup.retainedUntil).toLocaleDateString())).toBeInTheDocument();
    expect(screen.getByText(/Held for 13 days/)).toBeInTheDocument();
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

  test.each([['pg_dump', /make the disk larger and add copies afterwards/], ['mysqldump', /make the disk larger afterwards/]])(
    'says before a restore of a %s what comes back and what can be made larger', async (type, later) => {
      mockApi({ projectcontainers: true }, [{ ...backup, kind: 'database', type }]);
      renderSection();
      await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
      const box = await screen.findByTestId('held-restore-confirm');
      expect(box).toHaveTextContent('It comes back with one copy and the disk your plan starts with, even if the old one had more.');
      expect(box).toHaveTextContent(later);
      expect(box).toHaveTextContent(`the restore does not finish and the new database is removed. This backup stays until ${new Date(backup.retainedUntil).toLocaleDateString()}`);
      expect(box).toHaveTextContent('You can then download it and load it yourself into a database with a larger disk.');
      if (type === 'mysqldump') expect(box).not.toHaveTextContent(/add copies/);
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


  test('offers Restore and Download only where the server says they work, and says why not', async () => {
    mockApi({ projectcontainers: true }, [backup, notRestorable]);
    renderSection();
    await screen.findAllByTestId('held-backup');
    const [first, second] = screen.getAllByTestId('held-backup');
    expect(within(first).getByRole('button', { name: 'Restore' })).toBeEnabled();
    expect(within(first).getByRole('button', { name: 'Download' })).toBeEnabled();
    expect(within(second).getByRole('button', { name: 'Restore' })).toBeDisabled();
    expect(within(second).getByRole('button', { name: 'Restore' })).toHaveAttribute('title', 'Cannot be restored; download it instead');
    expect(within(second).getByRole('button', { name: 'Download' })).toBeEnabled();
  });

  test('a backup the server does not call restorable cannot be restored or downloaded', async () => {
    mockApi({ projectcontainers: true }, [{ ...backup, restorable: undefined, downloadable: undefined }]);
    renderSection();
    await screen.findByTestId('held-backup');
    expect(screen.getByRole('button', { name: 'Restore' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Download' })).toBeDisabled();
  });

  test('Restore asks first, then posts the name and says the new database is being loaded', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.post).mockResolvedValue({ data: { databaseId: 'newdb', projectId: 'prj-1', status: 'PROVISIONING' } } as never);
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
    expect(await screen.findByTestId('held-restore-confirm')).toHaveTextContent('Nothing that exists is changed');
    expect(api.post).not.toHaveBeenCalled();
    await userEvent.type(screen.getByLabelText(/Name for the new database/), ' restored ');
    await userEvent.click(screen.getByRole('button', { name: 'Restore into a new database' }));
    expect(await screen.findByRole('status')).toHaveTextContent('Restoring into a new database (newdb)');
    expect(api.post).toHaveBeenCalledWith(RESTORE_URL, { databaseName: 'restored' });
    expect(screen.queryByTestId('held-restore-confirm')).toBeNull();
  });

  // What each engine's restore leaves out (EXC-1331): the Postgres file holds the users, the MySQL dump never had them.
  test.each([
    ['pg_dump', 'The downloaded file still holds them.'],
    ['mysqldump', 'The downloaded file does not hold them either.'],
  ])('a %s restore says the app users are not brought back, before the start and after it', async (type, inFile) => {
    const said = `Your app's users and sign-in data are not brought back. ${inFile}`;
    mockApi({ projectcontainers: true }, [{ ...backup, kind: 'database', type }]);
    vi.mocked(api.post).mockResolvedValue({ data: { databaseId: 'newdb', projectId: 'prj-1', status: 'PROVISIONING' } } as never);
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
    expect(await screen.findByTestId('held-restore-confirm')).toHaveTextContent(said);
    await userEvent.click(screen.getByRole('button', { name: 'Restore into a new database' }));
    expect(await screen.findByRole('status')).toHaveTextContent(said);
  });

  test('a type it does not know says nothing about what the file holds', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
    const confirm = await screen.findByTestId('held-restore-confirm');
    expect(confirm).toHaveTextContent("Your app's users and sign-in data are not brought back.");
    expect(confirm).not.toHaveTextContent('downloaded file');
  });

  test.each([
    ['mysqldump', "This file does not hold your app's users and sign-in data."],
    ['pg_basebackup', "This file is a copy of the whole database server, so your app's users and sign-in data are in it."],
  ])('beside Download, a %s file says what it holds', async (type, said) => {
    mockApi({ projectcontainers: true }, [{ ...backup, kind: 'database', type }]);
    renderSection();
    expect(await screen.findByTestId('held-backup')).toHaveTextContent(said);
  });

  test.each([
    ['a Postgres dump', { kind: 'database', type: 'pg_dump' }],
    ['a MySQL one with nothing to download', { kind: 'database', type: 'mysqldump', downloadable: false }],
  ])('%s gets no line beside Download', async (_name, extra) => {
    mockApi({ projectcontainers: true }, [{ ...backup, ...extra }]);
    renderSection();
    expect(await screen.findByTestId('held-backup')).not.toHaveTextContent('This file');
  });

  test('Cancel posts nothing', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }));
    expect(screen.queryByTestId('held-restore-confirm')).toBeNull();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a refused restore shows the server\'s own words and keeps the confirmation open', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'your credit is used up, so this cannot start or grow' } } });
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Restore into a new database' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('your credit is used up');
    expect(screen.getByTestId('held-restore-confirm')).toBeInTheDocument();
    expect(screen.queryByRole('status')).toBeNull();
  });

  test('Download asks for a link and goes to it', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.post).mockResolvedValue({ data: { url: 'https://store.example/x?sig=1', expiresAt: '2026-12-14T10:15:00Z', filename: 'shop.dump' } } as never);
    const assign = vi.fn();
    vi.stubGlobal('location', { ...window.location, assign });
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Download' }));
    await waitFor(() => expect(assign).toHaveBeenCalledWith('https://store.example/x?sig=1'));
    expect(api.post).toHaveBeenCalledWith(LINK_URL);
    vi.unstubAllGlobals();
  });

  test('a download that is refused says so and goes nowhere', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'this held backup did not finish' } } });
    const assign = vi.fn();
    vi.stubGlobal('location', { ...window.location, assign });
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Download' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('did not finish');
    expect(assign).not.toHaveBeenCalled();
    vi.unstubAllGlobals();
  });

  test.each(['javascript:alert(1)', 'http://store.example/x', 'data:text/html,hi', 'not a url'])('a download link that is not https (%s) is never followed', async (url) => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.post).mockResolvedValue({ data: { url, expiresAt: '2026-12-14T10:15:00Z', filename: 'shop.dump' } } as never);
    const assign = vi.fn();
    vi.stubGlobal('location', { ...window.location, assign });
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Download' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('not a secure link');
    expect(assign).not.toHaveBeenCalled();
    vi.unstubAllGlobals();
  });

  test('a restore error and a download error are shown apart, and a new action clears the other', async () => {
    mockApi({ projectcontainers: true }, [backup]);
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'your credit is used up' } } });
    renderSection();
    await userEvent.click(await screen.findByRole('button', { name: 'Restore' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Restore into a new database' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('your credit is used up');

    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'this held backup did not finish' } } });
    await userEvent.click(screen.getByRole('button', { name: 'Download' }));
    const alerts = await screen.findAllByRole('alert');
    expect(alerts).toHaveLength(1);
    expect(alerts[0]).toHaveTextContent('did not finish');
    expect(screen.queryByText(/credit is used up/)).toBeNull();
  });
});

import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, render, screen, waitFor } from '@testing-library/react';
import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ProjectDiskBanner } from './ProjectDiskBanner';
import { api } from '../../../api/client';
import type { Alert } from '../../../api/alerts';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

const alert = (over: Partial<Alert>): Alert => ({
  id: 'a1', projectId: 'p1', severity: 'WARNING', message: 'The database disk is 82% full', metric: 'disk.usage.80',
  timestamp: '2026-12-21T10:00:00Z', resolved: false, ...over,
});

// Resolves once the alerts request has been answered, so "absent" is only asserted after the data is in.
function renderBanner(alerts: Alert[]) {
  vi.mocked(api.get).mockResolvedValue({ data: alerts } as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 60_000 } } })}>
      <MemoryRouter><ProjectDiskBanner projectId="p1" /></MemoryRouter>
    </QueryClientProvider>,
  );
}

async function answered() {
  await waitFor(() => expect(api.get).toHaveBeenCalledWith('/alerts/project/p1'));
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe('ProjectDiskBanner', () => {
  beforeEach(() => vi.clearAllMocks());

  // A MongoDB client cannot switch the hold off, so a document database is not told to delete with SQL.
  test('tells a read-only document database to drop or delete, not to use the SQL Editor', async () => {
    const readOnly = alert({ id: 'r1', severity: 'CRITICAL', message: 'The database is read-only', metric: 'database.readOnly' });
    vi.mocked(api.get).mockImplementation((async (path: string) =>
      ({ data: path.startsWith('/provision/') ? { projectId: 'p1', documentDb: true } : [readOnly] })) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter><ProjectDiskBanner projectId="p1" /></MemoryRouter>
      </QueryClientProvider>,
    );
    const way = await screen.findByText(/Adding and changing data is refused/);
    expect(way).toHaveTextContent('deleting documents and dropping collections still work');
    expect(way).toHaveTextContent('Drop a collection you no longer need (Documents page or MongoDB client)');
    expect(way).toHaveTextContent('up to 10 minutes');
    // The same claims as the server's texts (document_read_only_words_test.go).
    expect(way).toHaveTextContent('findOneAndDelete');
    expect(way).toHaveTextContent('to get space back');
    expect(way).toHaveTextContent('deletes reopen it only if your data takes less room than last time');
    expect(way).toHaveTextContent('Dropping collections or a bigger disk always works, or write to support');
    expect(way).toHaveTextContent('make the disk larger in Settings if your plan allows a larger one');
    expect(way).not.toHaveTextContent(/Contact us/);
    expect(screen.queryByRole('link', { name: 'SQL Editor' })).not.toBeInTheDocument();
  });

  // MySQL is held by its logins' rights: no statement opens it, and deleting needs none.
  test('tells a read-only MySQL database its own way out, not the Postgres one', async () => {
    const readOnly = alert({ id: 'r1', severity: 'CRITICAL', message: 'The database is read-only', metric: 'database.readOnly' });
    vi.mocked(api.get).mockImplementation((async (path: string) =>
      ({ data: path.startsWith('/provision/') ? { projectId: 'p1', databaseType: 'MYSQL' } : [readOnly] })) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter><ProjectDiskBanner projectId="p1" /></MemoryRouter>
      </QueryClientProvider>,
    );
    const wayOut = await screen.findByText(/Drop or empty \(TRUNCATE TABLE\)/);
    expect(wayOut).toHaveTextContent('Your MySQL client works as it is');
    expect(wayOut).toHaveTextContent('or make the disk larger in Settings if your plan allows a larger one, or write to support');
    expect(wayOut).toHaveTextContent('After you drop or empty tables, writing can take up to 10 minutes to come back');
    expect(wayOut).toHaveTextContent('gives no disk space back');
    expect(wayOut).toHaveTextContent('OPTIMIZE TABLE cannot be run while it is read-only');
    expect(wayOut).toHaveTextContent('Dropping and emptying are both refused for a table that other tables refer to');
    expect(wayOut).toHaveTextContent('A very large DELETE first needs more disk');
    expect(screen.queryByText(/SET TRANSACTION/)).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'SQL Editor' })).not.toBeInTheDocument();
  });

  // EXC-1305: writing does not come back the moment the room does.
  test('says how long writing can take to come back', async () => {
    renderBanner([alert({ id: 'r1', severity: 'CRITICAL', message: 'The database is read-only', metric: 'database.readOnly' })]);
    expect(await screen.findByText(/To delete data, start your SQL/)).toHaveTextContent(
      'After you drop or truncate tables, writing can take up to 10 minutes to come back',
    );
  });

  test('shows the 80% warning with a link to the alerts', async () => {
    renderBanner([alert({})]);
    expect(await screen.findByText('The database disk is 82% full')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Alerts' })).toHaveAttribute('href', '/project/p1/monitoring/alerts');
  });

  const DISK_80 = 'The database disk is 82% full';
  const DISK_90 = 'The database disk is 93% full';
  const UPLOADS = 'Backups of this database cannot be uploaded';
  const disk90 = alert({ id: 'a2', severity: 'CRITICAL', message: DISK_90, metric: 'disk.usage.90' });

  const bannerLines = async () => {
    const banner = await screen.findByTestId('project-disk-banner');
    return Array.from(banner.querySelectorAll('span.flex-1')).map((el) => el.textContent);
  };

  // EXC-1162: the 80% and 90% alerts are both open on a disk over 90%; only the higher one is news.
  test.each([
    ['the lower level first', [alert({}), disk90]],
    ['the higher level first', [disk90, alert({})]],
  ])('shows only the highest disk level, with %s', async (_, alerts) => {
    renderBanner(alerts);
    expect(await bannerLines()).toEqual([DISK_90]);
  });

  test('falls back to the 80% warning once the 90% one has closed', async () => {
    renderBanner([alert({}), alert({ ...disk90, resolved: true })]);
    expect(await bannerLines()).toEqual([DISK_80]);
  });

  test('keeps a notice of another kind beside the disk level, the most serious first', async () => {
    renderBanner([alert({}), alert({ id: 'a3', severity: 'CRITICAL', message: UPLOADS, metric: 'uploads.failing' })]);
    expect(await bannerLines()).toEqual([UPLOADS, DISK_80]);
  });

  test('keeps both upload problems, which are different things to fix', async () => {
    const waiting = 'Backup files are waiting to be uploaded';
    renderBanner([
      alert({ id: 'a3', severity: 'CRITICAL', message: UPLOADS, metric: 'uploads.failing' }),
      alert({ id: 'a4', severity: 'CRITICAL', message: waiting, metric: 'uploads.waiting' }),
    ]);
    expect(await bannerLines()).toEqual([UPLOADS, waiting]);
  });

  // EXC-1162: the mail goes out as the alert opens; an open page must not stay a minute behind it.
  test('reads the alerts again within 15 seconds', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      renderBanner([alert({})]);
      await screen.findByText(DISK_80);
      vi.mocked(api.get).mockResolvedValue({ data: [alert({}), disk90] } as never);
      await vi.advanceTimersByTimeAsync(15_000);
      expect(await screen.findByText(DISK_90)).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  // A hidden tab does not poll, and the app turns refetch-on-focus off; the warning turns it back on.
  test('reads the alerts again as soon as the tab is looked at', async () => {
    renderBanner([alert({})]);
    await screen.findByText(DISK_80);
    vi.mocked(api.get).mockResolvedValue({ data: [alert({}), disk90] } as never);
    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    expect(await screen.findByText(DISK_90)).toBeInTheDocument();
    focusManager.setFocused(undefined);
  });

  // EXC-1046: a read-only database needs a way out on screen, and the level warnings under it are old news.
  const readOnly = alert({ id: 'r1', severity: 'CRITICAL', metric: 'database.readOnly', message: 'The database is read-only because its disk is nearly full' });

  test.each(['database.readOnly', 'database.readOnly.rescued', 'database.readOnly.paid'])(
    'shows how to delete data for %s, in place of the disk level', async (metric) => {
      renderBanner([alert({}), disk90, { ...readOnly, metric }]);
      expect(await bannerLines()).toEqual([readOnly.message]);
      expect(screen.getByText('SET TRANSACTION READ WRITE;')).toBeInTheDocument();
      expect(screen.getByTestId('project-disk-banner')).toHaveTextContent('Room left by DELETE is looked for');
      expect(screen.getByRole('link', { name: 'SQL Editor' })).toHaveAttribute('href', '/project/p1/sql');
    });

  test('asks for nothing when our own uploads filled the disk', async () => {
    renderBanner([disk90, { ...readOnly, metric: 'database.readOnly.uploads', message: 'This is a problem on our side' },
      alert({ id: 'a3', severity: 'CRITICAL', message: UPLOADS, metric: 'uploads.failing' })]);
    expect(await bannerLines()).toEqual(['This is a problem on our side', UPLOADS]);
    expect(screen.queryByText('SET TRANSACTION READ WRITE;')).not.toBeInTheDocument();
  });

  test('is absent for resolved alerts and for alerts about something else', async () => {
    renderBanner([alert({ resolved: true }), alert({ id: 'cpu', metric: 'cpuUsagePercent', message: 'CPU usage at 95.0%' })]);
    await answered();
    expect(screen.queryByTestId('project-disk-banner')).not.toBeInTheDocument();
  });

  test('is absent when there are no alerts', async () => {
    renderBanner([]);
    await answered();
    expect(screen.queryByTestId('project-disk-banner')).not.toBeInTheDocument();
  });
});

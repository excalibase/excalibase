import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../api/client';
import { DbLogsTab } from './DbLogsTab';
import { database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const LOGS = ['2026-10-02 LOG: checkpoint complete', '2026-10-02 ERROR: relation "x" does not exist', '2026-10-02 WARNING: slow statement'].join('\n');

function open(page: unknown = { logs: LOGS }) {
  plane.routes['/provision/p1/logs*'] = page;
  plane.routes['/provision/p1'] = database();
  return renderTab(<DbLogsTab project={database()} />);
}

const logCalls = () => vi.mocked(api.get).mock.calls.map(([url]) => String(url)).filter((url) => url.includes('/logs'));

beforeEach(resetPlane);

describe('logs tab: level, live tail and the header strip', () => {
  test('the level filter keeps only the lines of that level', async () => {
    open();
    await screen.findByText(/checkpoint/);
    await userEvent.selectOptions(screen.getByLabelText('Level'), 'Error');
    expect(screen.getByText(/relation "x"/)).toBeInTheDocument();
    expect(screen.queryByText(/checkpoint complete/)).not.toBeInTheDocument();
    expect(screen.queryByText(/slow statement/)).not.toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText('Level'), 'Warning');
    expect(screen.getByText(/slow statement/)).toBeInTheDocument();
    expect(screen.queryByText(/relation "x"/)).not.toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText('Level'), 'Info');
    expect(screen.getByText(/checkpoint complete/)).toBeInTheDocument();
    expect(screen.queryByText(/slow statement/)).not.toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText('Level'), 'All levels');
    expect(screen.getAllByText(/2026-10-02/)).toHaveLength(3);
  });

  test('says how many lines are shown and that live tail is off until it is switched on', async () => {
    open();
    expect(await screen.findByText('3 lines')).toBeInTheDocument();
    const live = screen.getByRole('switch', { name: 'Live tail' });
    expect(live).not.toBeChecked();
    expect(screen.getByText('Live tail is off')).toBeInTheDocument();
    await userEvent.click(live);
    expect(screen.getByRole('switch', { name: 'Live tail' })).toBeChecked();
    expect(screen.getByText('Live tail is on')).toBeInTheDocument();
  });

  test('the lines are fetched again only while live tail is on', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      open();
      await screen.findByText(/checkpoint/);
      const before = logCalls().length;
      await act(async () => { await vi.advanceTimersByTimeAsync(31_000); });
      expect(logCalls().length).toBe(before);
      await userEvent.click(screen.getByRole('switch', { name: 'Live tail' }));
      await act(async () => { await vi.advanceTimersByTimeAsync(31_000); });
      expect(logCalls().length).toBeGreaterThan(before);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('logs tab: live tail polls (EXC-1266)', () => {
  test('a poll asks from the last line on screen and adds to the lines already shown', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const stamp = (secondsAgo: number) => new Date(Date.now() - secondsAgo * 1000).toISOString();
      const first = stamp(40);
      open({ logs: `${first} LOG: held line\n` });
      await screen.findByText(/held line/);
      expect(logCalls()[0]).not.toContain('after=');
      plane.routes['/provision/p1/logs*'] = { logs: `${stamp(5)} LOG: new line\n` };
      await userEvent.click(screen.getByRole('switch', { name: 'Live tail' }));
      await act(async () => { await vi.advanceTimersByTimeAsync(16_000); });
      expect(await screen.findByText(/new line/)).toBeInTheDocument();
      expect(screen.getByText(/held line/)).toBeInTheDocument();
      expect(logCalls().at(-1)).toContain(`after=${Date.parse(first)}`);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('logs tab', () => {
  test('shows the lines, colouring errors and warnings', async () => {
    open();
    expect(await screen.findByText(/relation "x" does not exist/)).toHaveClass('text-red-400');
    expect(screen.getByText(/slow statement/)).toHaveClass('text-yellow-400');
    expect(screen.getByText(/checkpoint complete/)).toHaveClass('text-text-secondary');
  });

  test('asks for the last hour first, and a wider range asks for more', async () => {
    open();
    await screen.findByText(/checkpoint/);
    expect(logCalls().at(-1)).toContain('since=1h');
    await userEvent.click(screen.getByRole('button', { name: '24h' }));
    await waitFor(() => expect(logCalls().at(-1)).toContain('since=24h'));
    expect(logCalls().at(-1)).toContain('lines=500');
    expect(screen.getByRole('button', { name: '24h' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('button', { name: '1h' })).toHaveAttribute('aria-pressed', 'false');
  });

  test('typing filters the loaded lines at once and reaches the server after a pause', async () => {
    open();
    await screen.findByText(/checkpoint/);
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search logs' }), 'ERROR');
    expect(screen.queryByText(/checkpoint complete/)).not.toBeInTheDocument();
    expect(screen.getByText(/relation "x"/)).toBeInTheDocument();
    await waitFor(() => expect(logCalls().at(-1)).toContain('q=ERROR'));
  });

  test('a search with no hits says so', async () => {
    open();
    await screen.findByText(/checkpoint/);
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search logs' }), 'zzz');
    expect(await screen.findByText('No matching log lines')).toBeInTheDocument();
  });

  test('no logs says so', async () => {
    open({ logs: '' });
    expect(await screen.findByText('No logs available')).toBeInTheDocument();
  });

  test('a plan with short retention hides the ranges beyond it and says how long logs are kept', async () => {
    open({ logs: LOGS, retentionHours: 24 });
    expect(await screen.findByTestId('log-retention')).toHaveTextContent('kept for 1 day');
    expect(screen.getByRole('button', { name: '24h' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '7d' })).not.toBeInTheDocument();
  });

  test('logs the server cannot read show why', async () => {
    plane.failing.add('/provision/p1/logs?lines=50&since=1h');
    plane.routes['/provision/p1'] = database();
    renderTab(<DbLogsTab project={database()} />);
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
  });

  test('a single host without log search says it is not offered, not that loading failed', async () => {
    const reason = 'log search is not turned on for this single host: switch on host monitoring to search the database logs';
    open({ logs: '', notOffered: reason });
    expect(await screen.findByTestId('logs-not-offered')).toHaveTextContent('Log search is not turned on for this single host: switch on host monitoring to search the database logs.');
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.queryByText('No logs available')).not.toBeInTheDocument();
    expect(screen.queryByRole('searchbox', { name: 'Search logs' })).not.toBeInTheDocument();
  });

  test('log drains are offered only with their feature on', async () => {
    plane.routes['/projects/p1/log-drains'] = [];
    open();
    await screen.findByText(/checkpoint/);
    await settle();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('/log-drains'))).toBe(false);
  });

  test('log drains are reachable below the lines with the feature on', async () => {
    plane.features = { logdrains: true };
    plane.routes['/projects/p1/log-drains'] = [];
    open();
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('/log-drains'))).toBe(true));
  });
});

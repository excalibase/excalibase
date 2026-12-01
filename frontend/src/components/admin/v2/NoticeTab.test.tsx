import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { NoticeTab, noticeProblem } from './NoticeTab';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const OPEN = { id: 'n1', text: 'Maintenance tonight', level: 'warning', startsAt: '2020-01-01T00:00:00Z', endsAt: '2099-01-01T00:00:00Z', createdBy: 'u1', createdAt: '2026-11-30T10:00:00Z' };
const PAST = { id: 'n0', text: 'Old incident', level: 'incident', startsAt: '2020-01-01T00:00:00Z', endsAt: '2020-01-02T00:00:00Z', createdBy: 'u1', createdAt: '2026-11-01T10:00:00Z' };

function renderTab(notices: unknown[]) {
  vi.mocked(api.get).mockResolvedValue({ data: { notices } } as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><NoticeTab /></QueryClientProvider>);
}

describe('the admin notice tab', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says when nothing is showing, after the list has loaded', async () => {
    renderTab([]);
    expect(await screen.findByTestId('no-open-notice')).toBeInTheDocument();
    expect(screen.queryByTestId('open-notice')).toBeNull();
  });

  test('shows the open notice and ends it', async () => {
    renderTab([OPEN, PAST]);
    expect(await screen.findByTestId('open-notice')).toHaveTextContent('Maintenance tonight');
    expect(screen.getByRole('region', { name: 'Earlier notices' })).toHaveTextContent('Old incident');
    await userEvent.click(screen.getByRole('button', { name: 'End notice' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/admin/console/notices/n1/end'));
  });

  test('previews what it would post, as plain text', async () => {
    renderTab([]);
    await screen.findByTestId('no-open-notice');
    await userEvent.type(screen.getByLabelText(/^Notice/), '<b>Stock nginx crashes</b>');
    const preview = screen.getByTestId('notice-preview');
    expect(preview).toHaveTextContent('<b>Stock nginx crashes</b>');
    expect(preview.querySelector('b')).toBeNull();
  });

  test('posts the text, level, link and an end time', async () => {
    renderTab([]);
    await screen.findByTestId('no-open-notice');
    await userEvent.type(screen.getByLabelText(/^Notice/), 'Known issue');
    await userEvent.selectOptions(screen.getByLabelText('Level'), 'incident');
    await userEvent.selectOptions(screen.getByLabelText('Shown for'), '6');
    await userEvent.type(screen.getByLabelText(/^Link/), 'https://status.example.com');
    const before = Date.now();
    await userEvent.click(screen.getByRole('button', { name: 'Post notice' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    const [url, body] = vi.mocked(api.post).mock.calls[0] as [string, { text: string; level: string; link: string; endsAt: string }];
    expect(url).toBe('/admin/console/notices');
    expect(body).toMatchObject({ text: 'Known issue', level: 'incident', link: 'https://status.example.com' });
    expect(Date.parse(body.endsAt) - before).toBeGreaterThan(5.9 * 3_600_000);
    expect(Date.parse(body.endsAt) - before).toBeLessThan(6.1 * 3_600_000);
  });

  test('will not post an empty notice or a link that is not https', async () => {
    renderTab([]);
    await screen.findByTestId('no-open-notice');
    const post = screen.getByRole('button', { name: 'Post notice' });
    expect(post).toBeDisabled();
    await userEvent.type(screen.getByLabelText(/^Notice/), 'x');
    expect(post).toBeEnabled();
    await userEvent.type(screen.getByLabelText(/^Link/), 'http://insecure.test');
    expect(post).toBeDisabled();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('shows the server refusal in its own words', async () => {
    renderTab([]);
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'invalid notice: ends_at is already past' } } });
    await screen.findByTestId('no-open-notice');
    await userEvent.type(screen.getByLabelText(/^Notice/), 'x');
    await userEvent.click(screen.getByRole('button', { name: 'Post notice' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('ends_at is already past');
  });

  test('the checks match the server limits', () => {
    const ok = { text: 'a', level: 'info' as const, link: '', hours: 1 };
    expect(noticeProblem(ok)).toBeNull();
    expect(noticeProblem({ ...ok, text: '  ' })).not.toBeNull();
    expect(noticeProblem({ ...ok, text: 'a'.repeat(281) })).not.toBeNull();
    expect(noticeProblem({ ...ok, text: 'a'.repeat(280) })).toBeNull();
    expect(noticeProblem({ ...ok, link: 'javascript:alert(1)' })).not.toBeNull();
  });
});

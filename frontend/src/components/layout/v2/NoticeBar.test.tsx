import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { NoticeBar } from './NoticeBar';
import { NoticeView, safeNoticeLink } from './NoticeView';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const FAR = '2099-01-01T00:00:00Z';
const notice = (over: object = {}) => ({ id: 'n1', text: 'Stock nginx images crash until 1.8.1 ships.', level: 'incident', endsAt: FAR, ...over });

// Reports when the notice request has been answered, so "the bar is absent" is only asserted afterwards.
async function renderBar(answer: unknown) {
  const get = vi.mocked(api.get);
  get.mockImplementation((() => (answer instanceof Error ? Promise.reject(answer) : Promise.resolve({ data: { notice: answer } }))) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><NoticeBar /></QueryClientProvider>);
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
  expect(get).toHaveBeenCalledWith('/notices/active');
}

const bar = () => screen.queryByTestId('notice-bar');

describe('the notice bar', () => {
  beforeEach(() => { localStorage.clear(); vi.clearAllMocks(); });
  afterEach(() => { vi.restoreAllMocks(); });

  test('shows the open notice with its level', async () => {
    await renderBar(notice());
    expect(bar()).toHaveTextContent('Stock nginx images crash until 1.8.1 ships.');
    expect(bar()).toHaveAttribute('data-level', 'incident');
  });

  test('shows nothing when there is no notice or the request fails', async () => {
    await renderBar(null);
    expect(bar()).toBeNull();
  });

  test('shows nothing when the request fails', async () => {
    await renderBar(new Error('down'));
    expect(bar()).toBeNull();
  });

  test('renders the text as plain text, never as HTML', async () => {
    await renderBar(notice({ text: '<img src=x onerror="alert(1)"><b>bold</b>' }));
    expect(bar()?.querySelector('img')).toBeNull();
    expect(bar()?.querySelector('b')).toBeNull();
    expect(bar()).toHaveTextContent('<img src=x onerror="alert(1)"><b>bold</b>');
  });

  test('a dismissal is remembered for that notice id and a new notice shows again', async () => {
    await renderBar(notice());
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss notice' }));
    expect(bar()).toBeNull();
    expect(JSON.parse(localStorage.getItem('studio.noticeDismissed') ?? '[]')).toEqual(['n1']);
    document.body.innerHTML = '';
    await renderBar(notice());
    expect(bar()).toBeNull();
    document.body.innerHTML = '';
    await renderBar(notice({ id: 'n2' }));
    expect(bar()).not.toBeNull();
  });

  test('still dismisses for the page when storage refuses every access', async () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('blocked'); });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('full'); });
    await renderBar(notice());
    expect(bar()).not.toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss notice' }));
    expect(bar()).toBeNull();
  });

  test('ignores a damaged dismissal entry', async () => {
    localStorage.setItem('studio.noticeDismissed', '{not json');
    await renderBar(notice());
    expect(bar()).not.toBeNull();
  });

  test('hides itself when the notice expires', async () => {
    await renderBar(notice({ endsAt: new Date(Date.now() + 400).toISOString() }));
    expect(bar()).not.toBeNull();
    await waitFor(() => expect(bar()).toBeNull(), { timeout: 3000 });
  });

  test('does not show a notice that has already ended', async () => {
    await renderBar(notice({ endsAt: '2020-01-01T00:00:00Z' }));
    expect(bar()).toBeNull();
  });

  test('links only to https and opens it safely', async () => {
    await renderBar(notice({ link: 'https://status.example.com/incident?id=1' }));
    const link = screen.getByRole('link', { name: 'Details' });
    expect(link).toHaveAttribute('href', 'https://status.example.com/incident?id=1');
    expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    expect(link).toHaveAttribute('target', '_blank');
  });

  test('leaves out a link that is not https', () => {
    for (const bad of ['javascript:alert(1)', 'http://x.test', 'data:text/html,x', 'https://u:p@x.test', 'not a url', undefined]) {
      expect(safeNoticeLink(bad)).toBeUndefined();
    }
    render(<NoticeView notice={{ text: 'hi', level: 'info', link: 'javascript:alert(1)' }} />);
    expect(screen.queryByRole('link')).toBeNull();
  });

  test('a preview has no dismiss button', () => {
    render(<NoticeView notice={{ text: 'hi', level: 'warning' }} />);
    expect(screen.queryByRole('button')).toBeNull();
    expect(bar()).toHaveAttribute('data-level', 'warning');
  });
});

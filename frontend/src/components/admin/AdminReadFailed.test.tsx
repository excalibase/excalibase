import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AdminReadFailed } from './AdminReadFailed';
import { NeedsAttention } from './NeedsAttention';
import { Loaded } from './analytics/AnalyticsKit';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

const refusal = { response: { status: 500, data: { error: 'the overview query timed out' } } };

describe('AdminReadFailed (States board: what happened, the data is safe, next step)', () => {
  test('says what failed, why, that nothing changed, and retries', async () => {
    const onRetry = vi.fn();
    render(<AdminReadFailed what="The overview" error={refusal} onRetry={onRetry} />);
    expect(screen.getByRole('alert')).toHaveTextContent('The overview could not be loaded');
    expect(screen.getByRole('alert')).toHaveTextContent('the overview query timed out');
    expect(screen.getByRole('alert')).toHaveTextContent('the overview query timed out. Nothing was changed');
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });
});

describe('AdminReadFailed with no reason from the server', () => {
  const count = (text: string | null, part: string) => (text ?? '').split(part).length - 1;

  test('a 5xx with no body says so once, and says nothing was changed once', () => {
    render(<AdminReadFailed what="The overview" error={{ response: { status: 503, data: '' } }} onRetry={vi.fn()} />);
    const text = screen.getByRole('alert').textContent;
    expect(text).toContain('The server did not say why: the server hit an error.');
    expect(count(text, 'Nothing was changed')).toBe(1);
    expect(text).not.toContain('.:');
  });

  test('a network error says the server could not be reached, once', () => {
    const error = Object.assign(new Error('Network Error'), { isAxiosError: true });
    render(<AdminReadFailed what="The overview" error={error} onRetry={vi.fn()} />);
    const text = screen.getByRole('alert').textContent;
    expect(text).toContain('could not be reached');
    expect(count(text, 'Nothing was changed')).toBe(1);
  });
});

describe('a failed admin read offers Try again and reads again', () => {
  test('Needs attention', async () => {
    vi.mocked(api.get).mockRejectedValue(refusal);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(<QueryClientProvider client={client}><MemoryRouter><NeedsAttention /></MemoryRouter></QueryClientProvider>);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('could not be loaded');
    vi.mocked(api.get).mockClear();
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/admin/console/overview'));
  });

  test('an analytics board', async () => {
    const refetch = vi.fn();
    render(<Loaded query={{ isLoading: false, error: refusal, refetch }}>{() => <p>data</p>}</Loaded>);
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(refetch).toHaveBeenCalledTimes(1);
  });
});

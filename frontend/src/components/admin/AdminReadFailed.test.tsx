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

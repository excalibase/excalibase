import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { AttentionChips } from './AttentionChips';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

type Storage = { projectsMeasured: number } | 'pending' | 'fails';

function renderChips(stillActive: number, storage: Storage = { projectsMeasured: 0 }, onGo = vi.fn()) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/admin/analytics/storage') {
      if (storage === 'pending') return new Promise(() => undefined) as never;
      if (storage === 'fails') return Promise.reject(new Error('boom')) as never;
      return Promise.resolve({ data: storage } as never);
    }
    return Promise.resolve({ data: { refusedStillActive: stillActive } } as never);
  });
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><AttentionChips onGo={onGo} /></QueryClientProvider>);
  return onGo;
}

const STORAGE_CHIP = /Storage numbers are not collected/;

describe('AttentionChips', () => {
  beforeEach(() => vi.clearAllMocks());

  test('names each problem and jumps to its tab', async () => {
    const onGo = renderChips(98);
    await userEvent.click(await screen.findByRole('button', { name: /98 accounts had a deploy refused/ }));
    expect(onGo).toHaveBeenLastCalledWith('analytics-abuse');
    await userEvent.click(await screen.findByRole('button', { name: STORAGE_CHIP }));
    expect(onGo).toHaveBeenLastCalledWith('analytics-storage');
  });

  test('one account is said in the singular', async () => {
    renderChips(1);
    expect(await screen.findByRole('button', { name: '1 account had a deploy refused and is still active' })).toBeInTheDocument();
  });

  test('drops the abuse chip when nobody is refused-but-active', async () => {
    renderChips(0);
    await screen.findByRole('button', { name: STORAGE_CHIP });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/admin/analytics/abuse'));
    expect(screen.queryByRole('button', { name: /deploy refused/ })).toBeNull();
  });

  test('no storage chip when databases were sampled', async () => {
    renderChips(5, { projectsMeasured: 3 });
    await screen.findByRole('button', { name: /5 accounts had a deploy refused/ });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/admin/analytics/storage'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByRole('button', { name: STORAGE_CHIP })).toBeNull();
  });

  test.each<[string, Storage]>([['still loading', 'pending'], ['failed', 'fails']])('no storage chip while the storage call is %s', async (_label, storage) => {
    renderChips(5, storage);
    await screen.findByRole('button', { name: /5 accounts had a deploy refused/ });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/admin/analytics/storage'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByRole('button', { name: STORAGE_CHIP })).toBeNull();
  });
});

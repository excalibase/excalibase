import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { PageTitle } from './PageTitle';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

function renderTitle(studioV2: boolean) {
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } } as never);
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <PageTitle>Realtime</PageTitle>
    </QueryClientProvider>,
  );
}

describe('PageTitle', () => {
  test('studio_v2: the page h1', async () => {
    renderTitle(true);
    expect(await screen.findByRole('heading', { level: 1, name: 'Realtime' })).toBeInTheDocument();
  });

  test('flag off: the h3 it always was', async () => {
    renderTitle(false);
    expect(await screen.findByRole('heading', { level: 3, name: 'Realtime' })).toBeInTheDocument();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });
});

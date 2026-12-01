import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ComponentType } from 'react';
import { api } from '../../api/client';
import { ContainersHeader } from './ContainerBits';
import { SitesHeader } from '../sites/SiteBits';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

type Header = ComponentType<{ title: string; subtitle: string }>;

function renderHeader(Header: Header, studioV2: boolean) {
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } } as never);
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <Header title="Things" subtitle="About things" />
    </QueryClientProvider>,
  );
}

describe.each([['Containers', ContainersHeader], ['Sites', SitesHeader]] as const)('%s header', (_name, Header) => {
  test('studio_v2: an h1', async () => {
    renderHeader(Header, true);
    expect(await screen.findByRole('heading', { level: 1, name: 'Things' })).toBeInTheDocument();
  });

  test('flag off: the old h3 and no h1', async () => {
    renderHeader(Header, false);
    expect(await screen.findByRole('heading', { level: 3, name: 'Things' })).toBeInTheDocument();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });
});

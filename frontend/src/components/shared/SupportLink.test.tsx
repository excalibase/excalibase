import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../api/client';
import { SupportLink } from './SupportLink';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

function renderLink(config: object) {
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', ...config } } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><SupportLink /><p>loaded marker</p></QueryClientProvider>);
}

describe('SupportLink', () => {
  test('is a mailto link to the configured support address', async () => {
    renderLink({ supportEmail: 'help@example.test' });
    const link = await screen.findByRole('link', { name: /contact support/i });
    expect(link).toHaveAttribute('href', 'mailto:help@example.test');
  });

  test('shows nothing when the server names no address', async () => {
    const view = renderLink({});
    await screen.findByText('loaded marker');
    await vi.waitFor(() => expect(api.get).toHaveBeenCalled());
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(view.queryByRole('link')).toBeNull();
  });
});

import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { NetRawBanner } from './NetRawBanner';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const LIST = '/admin/tenant-containers/net-raw';
const RECREATE = '/admin/tenant-containers/net-raw/recreate';

function renderBanner(held: Array<{ name: string; running: boolean }> | 'absent', singleHost = true) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', singleHost } } as never);
    return held === 'absent' ? Promise.reject(new Error('404')) : Promise.resolve({ data: { count: held.length, containers: held } } as never);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <NetRawBanner />
    </QueryClientProvider>,
  );
}

describe('NetRawBanner', () => {
  beforeEach(() => vi.clearAllMocks());

  test('names every database that holds NET_RAW and says nothing restarts unasked', async () => {
    renderBanner([{ name: 'excalibase-a-postgres', running: true }, { name: 'excalibase-b-postgres', running: false }]);
    expect(await screen.findByText('2 tenant containers hold NET_RAW')).toBeInTheDocument();
    expect(screen.getByText(/excalibase-a-postgres/)).toBeInTheDocument();
    expect(screen.getByText(/excalibase-b-postgres/)).toBeInTheDocument();
    expect(screen.getByText(/stopped one stays stopped/)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('is absent when nothing holds it, and where the route does not exist', async () => {
    const { container, unmount } = renderBanner([]);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(LIST));
    expect(container).toBeEmptyDOMElement();
    unmount();
    const off = renderBanner('absent');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(LIST));
    expect(off.container).toBeEmptyDOMElement();
  });

  test('never asks for the list off a single host, where the route does not exist', async () => {
    const { container } = renderBanner([{ name: 'excalibase-a-postgres', running: true }], false);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await waitFor(() => expect(container).toBeEmptyDOMElement());
    expect(api.get).not.toHaveBeenCalledWith(LIST);
  });

  test('recreates one database only after a second click, and sends its name alone', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderBanner([{ name: 'excalibase-a-postgres', running: true }, { name: 'excalibase-b-postgres', running: true }]);
    const user = userEvent.setup();
    const buttons = await screen.findAllByRole('button', { name: 'Recreate' });
    await user.click(buttons[1]);
    expect(api.post).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: 'Restart excalibase-b-postgres now' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(RECREATE, { name: 'excalibase-b-postgres' }));
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  test('cancelling restarts nothing', async () => {
    renderBanner([{ name: 'excalibase-a-postgres', running: true }]);
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Recreate' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Recreate' })).toBeInTheDocument();
  });

  test('a failed recreate shows the reason', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'recreate failed and was undone, the containers are as they were' } } });
    renderBanner([{ name: 'excalibase-a-postgres', running: true }]);
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Recreate' }));
    await user.click(screen.getByRole('button', { name: 'Restart excalibase-a-postgres now' }));
    expect(await screen.findByText(/was undone/)).toBeInTheDocument();
  });
});

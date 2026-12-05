import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { MoveControl } from './IsolationControls';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderControl(action: 'isolate' | 'restore' = 'isolate') {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MoveControl projectId="proj a/../x" label="alpha" action={action} />
    </QueryClientProvider>,
  );
}

describe('MoveControl', () => {
  beforeEach(() => vi.clearAllMocks());

  test('sends the trimmed reason to the project path, escaped', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p', host: 'p.db.example.com', pool: 'quarantine', serviceAddress: '203.0.113.20' } } as never);
    renderControl();
    await userEvent.click(screen.getByRole('button', { name: 'Isolate alpha' }));
    await userEvent.type(screen.getByLabelText('Reason'), '  flood  ');
    await userEvent.click(screen.getByRole('button', { name: 'Move alpha to the quarantine address' }));
    expect(vi.mocked(api.post)).toHaveBeenCalledWith('/admin/db-isolation/proj%20a%2F..%2Fx/isolate', { reason: 'flood' });
    expect(await screen.findByRole('status')).toHaveTextContent('p.db.example.com now points at 203.0.113.20; clients follow once cached DNS answers expire.');
  });

  test('a restore with no Service address does not show an empty one', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p', host: 'p.db.example.com', pool: 'default', serviceAddress: '' } } as never);
    renderControl('restore');
    await userEvent.click(screen.getByRole('button', { name: 'Restore alpha' }));
    await userEvent.type(screen.getByLabelText('Reason'), 'over');
    await userEvent.click(screen.getByRole('button', { name: 'Move alpha back to the shared address' }));
    expect(await screen.findByRole('status')).toHaveTextContent(/^p\.db\.example\.com is back on the shared address\.$/);
  });

  test('a reason of only spaces cannot be sent', async () => {
    renderControl();
    await userEvent.click(screen.getByRole('button', { name: 'Isolate alpha' }));
    await userEvent.type(screen.getByLabelText('Reason'), '   ');
    expect(screen.getByRole('button', { name: 'Move alpha to the quarantine address' })).toBeDisabled();
  });
});

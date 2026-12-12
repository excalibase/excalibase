import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PolicyEditor } from './PolicyEditor';
import { api } from '../../api/client';
import type { Policy } from '../../api/iam';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const policy = { id: 'pol-1', name: 'deployers', managed: false, version: 1, denyBearing: false, document: { version: 1, statements: [] } } as Policy;

function renderEditor(onClose: () => void, existing?: Policy) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}>
      <PolicyEditor orgId="o1" policy={existing} onClose={onClose} />
    </QueryClientProvider>,
  );
}

describe('PolicyEditor', () => {
  beforeEach(() => vi.clearAllMocks());

  test('a new policy cannot be saved without a name', () => {
    renderEditor(vi.fn());
    expect(screen.getByRole('button', { name: 'Save policy' })).toBeDisabled();
  });

  test('cancel closes without a call', async () => {
    const onClose = vi.fn();
    renderEditor(onClose, policy);
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onClose).toHaveBeenCalled();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a saved edit closes the editor', async () => {
    const onClose = vi.fn();
    vi.mocked(api.put).mockResolvedValue({ data: policy } as never);
    renderEditor(onClose, policy);
    await userEvent.click(screen.getByRole('button', { name: 'Save policy' }));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  test('a refused edit stays open with the server text', async () => {
    const onClose = vi.fn();
    vi.mocked(api.put).mockRejectedValue({ response: { status: 403, data: { error: 'an edit may not widen your own access' } } });
    renderEditor(onClose, policy);
    await userEvent.click(screen.getByRole('button', { name: 'Save policy' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('an edit may not widen your own access');
    expect(onClose).not.toHaveBeenCalled();
  });
});

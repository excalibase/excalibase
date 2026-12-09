import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createRef } from 'react';
import { CreateKeyForm } from './CreateKeyForm';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderForm(onCreated = vi.fn(), onError = vi.fn()) {
  vi.mocked(api.get).mockImplementation(async (url: string) => ({ data: url === '/orgs' ? [] : [] }) as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <CreateKeyForm nameRef={createRef<HTMLInputElement>()} onCreated={onCreated} onError={onError} />
    </QueryClientProvider>,
  );
  return { onCreated, onError };
}

describe('CreateKeyForm', () => {
  beforeEach(() => vi.clearAllMocks());

  test('offers only lifetimes that end', () => {
    renderForm();
    const values = within(screen.getByLabelText('Expires')).getAllByRole('option').map((o) => (o as HTMLOptionElement).value);
    expect(values).toEqual(['7d', '30d', '90d', '365d']);
  });

  test('sends write access when chosen and hands the issued key up', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { token: 'EXCKA.s', accessKeyId: 'EXCKA', secretAccessKey: 's', prefix: 'EXCKA', name: 'n' } } as never);
    const { onCreated } = renderForm();
    await u.type(screen.getByLabelText('Key name'), 'n');
    await u.selectOptions(screen.getByLabelText('Access'), 'write');
    await u.click(screen.getByRole('button', { name: /create access key/i }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/tokens', { name: 'n', scopes: ['read', 'write'], expiresIn: '90d' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(expect.objectContaining({ keyId: 'EXCKA', secret: 's', name: 'n', expiresAt: undefined })));
  });
});

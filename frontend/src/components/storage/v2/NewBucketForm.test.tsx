import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { NewBucketForm } from './NewBucketForm';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { post: vi.fn() } }));

function renderForm() {
  const onCreated = vi.fn();
  const onCancel = vi.fn();
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  render(<QueryClientProvider client={client}><NewBucketForm projectId="p1" onCreated={onCreated} onCancel={onCancel} /></QueryClientProvider>);
  return { onCreated, onCancel };
}

describe('NewBucketForm', () => {
  beforeEach(() => vi.clearAllMocks());

  test('Create stays off until a name is typed', () => {
    renderForm();
    expect(screen.getByRole('button', { name: 'Create bucket' })).toBeDisabled();
  });

  test('creates a public bucket and hands its name back', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { name: 'photos' } } as never);
    const { onCreated } = renderForm();
    await userEvent.type(screen.getByLabelText('Bucket name'), 'photos');
    await userEvent.click(screen.getByRole('checkbox'));
    await userEvent.click(screen.getByRole('button', { name: 'Create bucket' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/storage/buckets', { name: 'photos', public: true });
    await vi.waitFor(() => expect(onCreated).toHaveBeenCalledWith('photos'));
  });

  test.each([['ab', /3.63/], ['-photos', /hyphen/], ['Photos', /lowercase/]])('%s is refused before anything is sent', async (name, reason) => {
    const { onCreated } = renderForm();
    await userEvent.type(screen.getByLabelText('Bucket name'), name);
    await userEvent.click(screen.getByRole('button', { name: 'Create bucket' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(reason);
    expect(api.post).not.toHaveBeenCalled();
    expect(onCreated).not.toHaveBeenCalled();
  });

  test('a server refusal is shown and nothing is reported created', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'bucket name taken' } } });
    const { onCreated } = renderForm();
    await userEvent.type(screen.getByLabelText('Bucket name'), 'photos');
    await userEvent.click(screen.getByRole('button', { name: 'Create bucket' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('bucket name taken');
    expect(onCreated).not.toHaveBeenCalled();
  });

  test('Cancel closes the form', async () => {
    const { onCancel } = renderForm();
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onCancel).toHaveBeenCalled();
  });
});

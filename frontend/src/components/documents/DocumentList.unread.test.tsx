import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DocumentList } from './DocumentList';
import { api } from '../../api/client';

vi.mock('../../hooks/useProjectRole', async (original) => (await import('../../test/projectRole')).asOwner(original));
vi.mock('./QueryBar', () => ({ QueryBar: () => null }));
vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const collectionRef = { projectId: 'p1', database: 'shop', collection: 'notes' };

describe('DocumentList that could not be read', () => {
  test('shows the reason and claims no number of documents', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 503, data: { error: 'The database cannot be reached right now.' } } });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <DocumentList collectionRef={collectionRef} />
      </QueryClientProvider>,
    );
    expect(await screen.findByRole('alert')).toHaveTextContent('cannot be reached right now');
    expect(screen.queryByTestId('page-range')).not.toBeInTheDocument();
    expect(screen.queryByText('No documents match.')).not.toBeInTheDocument();
  });
});

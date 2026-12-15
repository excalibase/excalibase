import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { CreateTablePanel } from './CreateTablePanel';

vi.mock('../../api/client', () => ({ api: { post: vi.fn(), put: vi.fn() } }));

function renderPanel(canGrantRead: boolean) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <CreateTablePanel open onClose={vi.fn()} projectId="p1" canGrantRead={canGrantRead} />
    </QueryClientProvider>,
  );
}

describe('Create Table: API access', () => {
  test('says plainly that with nothing ticked the API cannot read the table', () => {
    renderPanel(true);
    const note = screen.getByTestId('api-access-note');
    expect(note).toHaveTextContent('With nothing ticked, the API cannot read this table.');
  });

  test('the explanation is readable text, not the dim tertiary grey', () => {
    renderPanel(true);
    const note = screen.getByTestId('api-access-note');
    expect(note.className).toContain('text-text-secondary');
    expect(note.className).not.toContain('text-text-tertiary');
  });

  test('the choice is a visible heading with both roles offered', () => {
    renderPanel(true);
    expect(screen.getByText('API access').className).toContain('text-text-primary');
    expect(screen.getByLabelText('Anyone can read (anon)')).toBeInTheDocument();
    expect(screen.getByLabelText('Signed-in users can read (user)')).toBeInTheDocument();
  });

  // The control: a caller who cannot grant never sees the choice.
  test('is absent for a caller who cannot grant read', () => {
    renderPanel(false);
    expect(screen.queryByTestId('api-access-note')).toBeNull();
  });
});

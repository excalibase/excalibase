import { describe, test, expect, beforeEach, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ProjectSwitcher } from './ProjectSwitcher';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

let down: string;

function show() {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === down) throw new Error('503');
    if (url === '/provision') return { data: [{ projectId: 'db-1', tier: 'FREE' }] } as never;
    return { data: [] } as never;
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter><ProjectSwitcher /></MemoryRouter>
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByTestId('project-switcher'));
}

describe('the switcher with a list that cannot be read', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(['/provision', '/projects'])('%s failing says so, not "No projects", and can be tried again', async (url) => {
    down = url;
    show();
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load projects');
    expect(screen.queryByText('No projects')).not.toBeInTheDocument();
    down = '';
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByText('db-1')).toBeInTheDocument();
  });
});

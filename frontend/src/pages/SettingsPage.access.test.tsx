import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { DangerZone } from './SettingsPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn() } }));

const project = { projectId: 'p-1', orgId: 'o-1', status: 'ACTIVE' } as DatabaseInstance;

function show(actions: Record<string, boolean> | Error) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/orgs/o-1/my-access') {
      return actions instanceof Error ? Promise.reject(actions) : (Promise.resolve({ data: { actions } }) as never);
    }
    return Promise.resolve({ data: [] } as never);
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <DangerZone project={project} protectedFromDeletion={false} onDelete={() => undefined} deleting={false} deleteError={null} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('Danger Zone follows what the server says the person may do', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'user' } } as never);
  });

  test('a person who may delete and protect has both buttons on', async () => {
    show({ 'project:Delete': true, 'project:SetDeletionProtection': true });
    await waitFor(() => expect(screen.getByTestId('delete-project-btn')).toBeEnabled());
    expect(screen.getByTestId('deletion-protection-btn')).toBeEnabled();
  });

  test('a person who may not delete has the button off, with the reason, once the answer is in', async () => {
    show({ 'project:Delete': false, 'project:SetDeletionProtection': true });
    await waitFor(() => expect(screen.getByTestId('deletion-protection-btn')).toBeEnabled());
    const button = screen.getByTestId('delete-project-btn');
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute('title', expect.stringContaining('does not allow'));
  });

  test('a person who may not change protection has that button off', async () => {
    show({ 'project:Delete': true, 'project:SetDeletionProtection': false });
    await waitFor(() => expect(screen.getByTestId('delete-project-btn')).toBeEnabled());
    expect(screen.getByTestId('deletion-protection-btn')).toBeDisabled();
  });

  test('an answer that cannot be read leaves both off', async () => {
    show(new Error('down'));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/o-1/my-access'));
    expect(screen.getByTestId('delete-project-btn')).toBeDisabled();
    expect(screen.getByTestId('deletion-protection-btn')).toBeDisabled();
  });

  test('a platform admin keeps both on', async () => {
    useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'platform_admin' } } as never);
    show(new Error('not a member'));
    await waitFor(() => expect(screen.getByTestId('delete-project-btn')).toBeEnabled());
    expect(screen.getByTestId('deletion-protection-btn')).toBeEnabled();
  });
});

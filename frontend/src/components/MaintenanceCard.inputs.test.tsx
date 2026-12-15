import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MaintenanceCard } from './MaintenanceCard';
import { INPUT_CLASS, COMPACT_INPUT_CLASS } from './ui/inputStyles';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const project = { projectId: 'p-1', orgId: 'o-1', status: 'ACTIVE' } as DatabaseInstance;

describe('MaintenanceCard fields', () => {
  test('every field uses the shared dark input style, never an unthemed surface', async () => {
    useAuthStore.setState({ user: { id: 'u1', username: 'u', email: 'u@e.test', role: 'platform_admin' }, isAuthenticated: true });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/provision/p-1/maintenance-window') return { data: { window: 'sunday 02:00', durationMinutes: 120, autoMinorVersionUpgrade: true } };
      return { data: [] };
    }) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MaintenanceCard project={project} />
      </QueryClientProvider>,
    );
    const fields = [await screen.findByLabelText('Day'), screen.getByLabelText('Start time (UTC)'), screen.getByLabelText('Length (minutes)')];
    for (const field of fields) {
      expect(field.className).toContain(COMPACT_INPUT_CLASS);
      expect(field.className).not.toContain('surface-primary');
    }
    expect(INPUT_CLASS).toContain('bg-bg-secondary');
  });
});

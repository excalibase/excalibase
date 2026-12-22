import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ClusterSettingsCard } from './ClusterSettingsCard';
import { COMPACT_INPUT_CLASS } from './ui/inputStyles';
import { api } from '../api/client';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const settings = {
  projectId: 'p-1', tier: 'FREE', orgTier: 'FREE', storageSize: '2Gi', storageStart: '5Gi', storageLimit: '5Gi',
  storageUsedBytes: 1, canChange: true, instances: 1, maxCopies: 0, growRestartsPrimary: false,
  planChangeRestarts: false, readLoginOffered: false, serverless: false,
  serverlessOffered: false, cpu: '0.5', memory: '512Mi', parameters: {}, tunableParameters: ['jit', 'work_mem'],
};

describe('Postgres settings form', () => {
  test('each setting name sits next to its input in the shared dark style', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: settings } as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ClusterSettingsCard project={{ projectId: 'p-1', status: 'ACTIVE' } as DatabaseInstance} />
      </QueryClientProvider>,
    );
    const row = await screen.findByTestId('param-work_mem');
    const input = row.querySelector('input') as HTMLInputElement;
    expect(input.className).toContain(COMPACT_INPUT_CLASS);
    expect(row.className).not.toContain('justify-between');
    expect(row.firstElementChild).toHaveTextContent('work_mem');
    expect(row.firstElementChild?.nextElementSibling).toBe(input);
  });
});

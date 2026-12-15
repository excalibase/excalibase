import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { InstanceDetailPage } from './InstanceDetailPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const RUNNING = {
  projectId: 'proj-6swscfi6vm', projectName: 'test1', orgId: 'o-1', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE',
  currentStage: 'COMPLETED', namespace: 'ns', host: 'h', port: '5432', databaseName: 'app', deletionProtection: false,
  createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
};

function renderOverview(instance: Record<string, unknown>, studioV2 = true) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } };
    if (url === `/provision/${RUNNING.projectId}`) return { data: instance };
    return { data: [] };
  }) as never);
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[`/project/${RUNNING.projectId}/database/overview`]}>
        <Routes><Route path="/project/:projectId/database/overview" element={<InstanceDetailPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('database overview (studio_v2)', () => {
  beforeEach(() => vi.clearAllMocks());

  test('has no Delete project button: deleting lives in Settings only', async () => {
    renderOverview(RUNNING);
    await screen.findByRole('heading', { level: 1, name: 'test1' });
    expect(screen.queryByTestId('deprovision-btn')).toBeNull();
    expect(screen.queryByRole('button', { name: /delete project/i })).toBeNull();
  });

  test('the heading is the project name and the id is secondary text', async () => {
    renderOverview(RUNNING);
    const heading = await screen.findByRole('heading', { level: 1, name: 'test1' });
    expect(heading).not.toHaveTextContent('proj-6swscfi6vm');
    expect(screen.getByTestId('project-id')).toHaveTextContent('proj-6swscfi6vm');
  });

  test('falls back to the id when the project has no name', async () => {
    renderOverview({ ...RUNNING, projectName: undefined });
    expect(await screen.findByRole('heading', { level: 1, name: 'proj-6swscfi6vm' })).toBeInTheDocument();
  });

  test('offers Open SQL editor as the primary action', async () => {
    renderOverview(RUNNING);
    const link = await screen.findByRole('link', { name: /open sql editor/i });
    expect(link).toHaveAttribute('href', '/project/proj-6swscfi6vm/sql');
  });

  test('a running project keeps the provisioning pipeline collapsed until asked', async () => {
    renderOverview(RUNNING);
    const toggle = await screen.findByRole('button', { name: /provisioning steps/i });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByText('Validating')).toBeNull();
    await userEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByText('Validating')).toBeInTheDocument();
  });

  // The control of the test above: a project still being created shows its pipeline at once.
  test('a project still provisioning shows the pipeline without a click', async () => {
    renderOverview({ ...RUNNING, status: 'PROVISIONING', currentStage: 'WAITING_FOR_READY' });
    await screen.findByRole('heading', { level: 1, name: 'test1' });
    expect(await screen.findByText('Validating')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /provisioning steps/i })).toBeNull();
  });

  test('a failed project shows the pipeline without a click', async () => {
    renderOverview({ ...RUNNING, status: 'FAILED', currentStage: 'FAILED', failureReason: 'boom' });
    expect(await screen.findByText('Validating')).toBeInTheDocument();
  });
});

describe('database overview with studio_v2 off', () => {
  beforeEach(() => vi.clearAllMocks());

  test('keeps the Delete project button and the id heading', async () => {
    renderOverview(RUNNING, false);
    expect(await screen.findByTestId('deprovision-btn')).toBeInTheDocument();
    const page = screen.getByTestId('deprovision-btn').closest('div[class*="max-w-6xl"]') as HTMLElement;
    expect(within(page).getByRole('heading', { name: 'proj-6swscfi6vm' })).toBeInTheDocument();
  });
});

import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AllLogsV2 } from './AllLogsV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));
vi.mock('../../LogDrainsCard', () => ({ LogDrainsCard: () => <p>log drains</p> }));
const role = vi.hoisted(() => ({ canDevelop: true, failed: false }));
vi.mock('../../../hooks/useProjectRole', () => ({ useProjectRole: () => ({ role: 'x', canAdmin: false, isLoading: false, ...role }) }));

const HOSTILE = '<img src=x onerror=alert(1)> <a href="https://evil.example">click</a>';

function serve(routes: Record<string, unknown>) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    const hit = Object.entries(routes).find(([prefix]) => url.startsWith(prefix));
    if (hit?.[1] instanceof Error) throw { response: { status: 403, data: { error: 'no' } } };
    return { data: hit ? hit[1] : [] };
  }) as never);
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/monitoring/logs']}>
        <Routes><Route path="/project/:projectId/monitoring/logs" element={<AllLogsV2 />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('AllLogsV2', () => {
  beforeEach(() => { vi.clearAllMocks(); role.canDevelop = true; role.failed = false; });

  test('renders log text as plain text: no markup, no links, nothing in the address', async () => {
    serve({ '/provision/p1/logs': { logs: `${HOSTILE}\n` } });
    const { container } = renderPage();
    expect(await screen.findByText(HOSTILE)).toBeInTheDocument();
    expect(container.querySelector('img')).toBeNull();
    expect(screen.queryByRole('link')).toBeNull();
    expect(window.location.href).not.toContain('evil');
    expect(JSON.stringify({ ...localStorage })).not.toContain('evil');
  });

  test('without the Developer role nothing is read and the page says why', async () => {
    role.canDevelop = false;
    serve({});
    renderPage();
    expect(await screen.findByTestId('logs-need-developer')).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => /logs|functions|apps/.test(String(url)))).toBe(false);
  });

  test('a refused source gets its own message and the others still show', async () => {
    serve({
      '/provision/p1/logs': { logs: '2026-12-08T10:00:00Z UTC ok line\n' },
      '/projects/p1/apps/': new Error('refused'),
    });
    renderPage();
    expect(await screen.findByTestId('log-source-apps')).toHaveTextContent(/not allowed to read/);
    expect(screen.getByText(/ok line/)).toBeInTheDocument();
    expect(screen.queryByTestId('log-empty')).toBeNull();
  });

  test('no lines is not presented as proof that nothing happened', async () => {
    serve({ '/provision/p1/logs': { logs: '' } });
    renderPage();
    expect(await screen.findByTestId('log-empty')).toHaveTextContent(/does not show that nothing happened/);
  });
});

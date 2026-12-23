import { render } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ReactElement } from 'react';

// Renders a page under its real path, with the other places it can go as markers.
export function renderAt(page: ReactElement, pattern: string, path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path={pattern} element={page} />
          <Route path="/project/:projectId/workflows" element={<p>list page</p>} />
          <Route path="/project/:projectId/workflows/:workflowId" element={<p>saved page</p>} />
          <Route path="/project/:projectId/workflow-runs/:executionId" element={<p>run page</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

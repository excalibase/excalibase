import { describe, test, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { DatabaseTabRoute } from './V2PanelRedirects';

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname + search}</p>;
}

function renderAt(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/project/:projectId/database/tables" element={<DatabaseTabRoute tab="data" />} />
        <Route path="/project/:projectId/database/overview" element={<DatabaseTabRoute tab="overview" />} />
        <Route path="/project/:projectId/operations/backups" element={<DatabaseTabRoute tab="backups" />} />
        <Route path="/project/:projectId/monitoring/metrics" element={<DatabaseTabRoute tab="metrics" />} />
        <Route path="/project/:projectId/monitoring/logs" element={<DatabaseTabRoute tab="logs" />} />
        <Route path="/project/:projectId" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('old project URLs open the new shell', () => {
  test.each([
    ['/project/p1/database/tables', 'data'],
    ['/project/p1/database/overview', 'overview'],
    ['/project/p1/operations/backups', 'backups'],
    ['/project/p1/monitoring/metrics', 'metrics'],
    ['/project/p1/monitoring/logs', 'logs'],
  ])('%s opens the database panel on %s', async (path, tab) => {
    renderAt(path);
    expect(await screen.findByTestId('where')).toHaveTextContent(`/project/p1?service=database&tab=${tab}`);
  });

  test('other query parameters go along', async () => {
    renderAt('/project/p1/database/tables?x=1');
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?x=1&service=database&tab=data');
  });
});

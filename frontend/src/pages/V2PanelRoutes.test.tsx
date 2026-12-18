import { describe, expect, test } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { BackupsRoute, MetricsRoute, SchemaRoute, SqlEditorRoute, TablePermissionsRoute, TablesPanelRoute } from './V2PanelRoutes';

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname}{search}</p>;
}

function renderAt(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/project/:projectId" element={<Where />} />
        <Route path="/project/:projectId/database/tables" element={<TablesPanelRoute />} />
        <Route path="/project/:projectId/sql" element={<SqlEditorRoute />} />
        <Route path="/project/:projectId/schema" element={<SchemaRoute />} />
        <Route path="/project/:projectId/database/tables/:schema/:table/permissions" element={<TablePermissionsRoute />} />
        <Route path="/project/:projectId/operations/backups" element={<BackupsRoute />} />
        <Route path="/project/:projectId/monitoring/metrics" element={<MetricsRoute />} />
      </Routes>
    </MemoryRouter>,
  );
}

const CASES: [string, string][] = [
  ['/project/p1/database/tables', '/project/p1?service=database&tab=data'],
  ['/project/p1/sql', '/project/p1?service=database&tab=data&view=sql'],
  ['/project/p1/schema', '/project/p1?service=database&tab=data&view=schema'],
  ['/project/p1/database/tables/public/orders/permissions', '/project/p1?service=database&tab=data&view=api&table=orders'],
  ['/project/p1/operations/backups', '/project/p1?service=database&tab=backups'],
  ['/project/p1/monitoring/metrics', '/project/p1?service=database&tab=metrics'],
];

describe('the database page URLs', () => {
  test.each(CASES)('%s opens the panel', async (from, to) => {
    renderAt(from);
    expect(await screen.findByTestId('where')).toHaveTextContent(to);
  });
});

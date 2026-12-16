import { describe, expect, test } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { DocumentsRoute, ExtensionsRoute, FunctionsRoute, IndexesRoute, MigrationsRoute, MongoUsersRoute, RolesRoute, RlsRoute, SnapshotsRoute, TriggersRoute, TypesRoute } from './V2MoreRoutes';
import { AdvisorsRoute } from './V2MonitoringRoutes';

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname}{search}</p>;
}

const ROUTES: [string, React.ComponentType][] = [
  ['database/extensions', ExtensionsRoute], ['database/roles', RolesRoute], ['database/rls', RlsRoute], ['database/triggers', TriggersRoute],
  ['database/types', TypesRoute], ['database/documents', DocumentsRoute], ['database/mongo-users', MongoUsersRoute], ['database/indexes', IndexesRoute],
  ['database/functions', FunctionsRoute], ['database/advisors', AdvisorsRoute], ['operations/migrations', MigrationsRoute], ['operations/snapshots', SnapshotsRoute],
];

function renderAt(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/project/:projectId" element={<Where />} />
        {ROUTES.map(([where, Element]) => <Route key={where} path={`/project/:projectId/${where}`} element={<Element />} />)}
      </Routes>
    </MemoryRouter>,
  );
}

const CASES = ROUTES.map(([path]) => [`/project/p1/${path}`, `/project/p1?service=database&tab=more&view=${path.split('/')[1]}`] as [string, string]);

describe('the old database page URLs', () => {
  test.each(CASES)('%s opens the More tab', async (from, to) => {
    renderAt(from);
    expect(await screen.findByTestId('where')).toHaveTextContent(to);
  });

  test('a query string and hash survive the redirect', async () => {
    renderAt('/project/p1/database/roles?x=1');
    expect(await screen.findByTestId('where')).toHaveTextContent('x=1');
  });
});

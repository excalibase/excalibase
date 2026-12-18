import { describe, test, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { AppDetailRoute, SiteDetailRoute } from './V2ServiceRoutes';

function Where() {
  const { pathname, search, hash } = useLocation();
  return <p data-testid="where">{pathname + search + hash}</p>;
}

function renderAt(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/project/:projectId/containers/:appId" element={<AppDetailRoute />} />
        <Route path="/project/:projectId/sites/:siteId" element={<SiteDetailRoute />} />
        <Route path="/project/:projectId" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('app and site detail routes', () => {
  test('an app URL opens the app panel on the services view', async () => {
    renderAt('/project/p1/containers/api');
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=app%3Aapi');
  });

  test('a site URL opens the site panel on the services view', async () => {
    renderAt('/project/p1/sites/web');
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=site%3Aweb');
  });

  test('the link\'s tab and fragment go along to the panel', async () => {
    renderAt('/project/p1/containers/api?tab=deploys#builds');
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=app%3Aapi&tab=deploys#builds');
  });

  test('an id the panel cannot name opens the services view with no panel', async () => {
    renderAt('/project/p1/containers/..%2Fx');
    expect(await screen.findByTestId('where')).toHaveTextContent(/^\/project\/p1$/);
  });

  test('a project id with a slash stays one path segment', async () => {
    renderAt('/project/..%2Fadmin/containers/x');
    expect(await screen.findByTestId('where')).toHaveTextContent(/^\/project\/\.\.%2Fadmin\?service=app%3Ax$/);
  });
});

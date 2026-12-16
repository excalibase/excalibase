/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

// EXC-762 PR 10: under studio_v2 no route renders a v1 page. This reads the route table and sorts every routed page
// into one of two kinds; a route added later fails here until somebody says which kind it is.
//   - a switch file (pages/V2*Routes.tsx, pages/flagged.tsx): picks the v2 page when studio_v2 is on;
//   - a page on the canvas for every install (listed below with the PR that put it there).
const SRC = join(__dirname, '..');
const app = readFileSync(join(SRC, 'App.tsx'), 'utf8');

const ON_THE_CANVAS: Record<string, string> = {
  LoginPage: 'PR 6', RegisterPage: 'PR 6', VerifyEmailPage: 'PR 6', ForgotPasswordPage: 'PR 6', ResetPasswordPage: 'PR 6',
  SetupPage: 'PR 10', OAuthCompletePage: 'PR 10', EmailChangeConfirmPage: 'PR 10', EmailChangeRevertPage: 'PR 10',
  CancelDeletionPage: 'PR 10', ConfirmDeletionPage: 'PR 10', DeletionScheduledPage: 'PR 10',
  DashboardPage: 'PR 1 (home; v1 branch only with the flag off)', OrgsPage: 'PR 9', OrgDetailPage: 'PR 5 (v1 branch only with the flag off)',
  InstancesPage: 'redirects into the project shell', ProjectContainerPage: 'PR 9', InstanceDetailPage: 'PR 3 (v1 branch only with the flag off)',
  PlatformAdminPage: 'PR 6 and PR 10', AdminUserDetailPage: 'PR 10', HostMonitoringPage: 'PR 10',
  ContainersPage: 'PR 9', ContainerTemplatesPage: 'PR 9', ContainerFormPage: 'PR 9 (restyled; it has no flag-off version of its own)', ContainerPipelinePage: 'PR 9', SitesPage: 'PR 9',
  AccessKeysPage: 'PR 5 (v1 branch only with the flag off)', AccountSecurityPage: 'PR 5 (shows the Account page with the flag on)',
  AccountPage: 'PR 5', UsagePage: 'PR 5', OnboardingPage: 'PR 2', ProjectVariablesPage: 'PR 4',
};

interface RoutedPage { readonly name: string; readonly file: string }

// const Name = lazy(() => import('./path').then(m => ({ default: m.Export })))
function lazyPages(): Map<string, string> {
  const pages = new Map<string, string>();
  for (const match of app.matchAll(/const (\w+) = lazy\(\(\) => import\('([^']+)'\)/g)) pages.set(match[1], match[2]);
  return pages;
}

function routedPages(): RoutedPage[] {
  const lazy = lazyPages();
  const used = new Set<string>();
  for (const match of app.matchAll(/element=\{([^}]*(?:\{[^}]*\}[^}]*)*)\}/g)) {
    for (const name of match[1].matchAll(/<(\w+)/g)) used.add(name[1]);
  }
  return [...used].filter((name) => lazy.has(name)).map((name) => ({ name, file: lazy.get(name) as string }));
}

const isSwitch = (file: string) => /\/V2\w*Routes$/.test(file) || file.endsWith('/flagged');

describe('no route renders a v1 page under studio_v2', () => {
  const pages = routedPages();

  it('reads the route table', () => {
    expect(pages.length).toBeGreaterThan(50);
    expect(app.match(/<Route\b/g)?.length ?? 0).toBeGreaterThan(70);
  });

  it('every routed page is a v2 switch or is listed as on the canvas', () => {
    const unknown = pages.filter((page) => !isSwitch(page.file) && !(page.name in ON_THE_CANVAS)).map((page) => `${page.name} (${page.file})`);
    expect(unknown).toEqual([]);
  });

  it('the list holds no page the table no longer routes to', () => {
    const routed = new Set(pages.map((page) => page.name));
    expect(Object.keys(ON_THE_CANVAS).filter((name) => !routed.has(name))).toEqual([]);
  });

  it('no routed element still wraps a page in the flag-off layouts', () => {
    expect(app).not.toMatch(/IconRail|<PlatformLayout\b|<ProjectLayout\b|<AuthLayout\b/);
  });
});

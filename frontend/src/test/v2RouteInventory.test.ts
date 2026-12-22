/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

// This reads the route table: every page App.tsx loads lazily is listed below with the PR that put it on the canvas, so
// a page added later fails here until somebody lists it. The pages in pages/V2*Routes.tsx are the canvas pages and the
// redirects into the project shell; App.tsx imports those directly.
const SRC = join(__dirname, '..');
const app = readFileSync(join(SRC, 'App.tsx'), 'utf8');

const ON_THE_CANVAS: Record<string, string> = {
  LoginPage: 'PR 6', RegisterPage: 'PR 6', VerifyEmailPage: 'PR 6', ForgotPasswordPage: 'PR 6', ResetPasswordPage: 'PR 6',
  SshKeysPage: 'EXC-966 (no canvas screen; built like the Account pages)', SshKeyConfirmPage: 'EXC-966 (no canvas screen; built like the mail link pages)',
  SetupPage: 'PR 10', OAuthCompletePage: 'PR 10', EmailChangeConfirmPage: 'PR 10', EmailChangeRevertPage: 'PR 10',
  CancelDeletionPage: 'PR 10', ConfirmDeletionPage: 'PR 10', DeletionScheduledPage: 'PR 10', DeleteNowLinkPage: 'PR 10',
  DashboardPage: 'PR 1 (home)', OrgsPage: 'PR 9', OrgDetailPage: 'PR 5',
  InstancesPage: 'redirects into the project shell', ProjectContainerPage: 'PR 9', InstanceDetailPage: 'PR 3',
  PlatformAdminPage: 'PR 6 and PR 10', AdminUserDetailPage: 'PR 10', HostMonitoringPage: 'PR 10',
  ContainersPage: 'PR 9', ContainerTemplatesPage: 'PR 9', ContainerFormPage: 'PR 9 (restyled)', ContainerPipelinePage: 'PR 9', SitesPage: 'PR 9',
  AccessKeysPage: 'PR 5', AccountSecurityPage: 'PR 5 (shows the Account page)',
  AuthLayoutV2: 'PR 6 (layout)', ProjectShell: 'PR 1 (layout)', ProjectServicesPage: 'PR 3',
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

describe('every routed page is on the canvas', () => {
  const pages = routedPages();

  it('reads the route table', () => {
    expect(pages.length).toBeGreaterThan(30);
    expect(app.match(/<Route\b/g)?.length ?? 0).toBeGreaterThan(70);
  });

  it('every lazy-loaded routed page is listed as on the canvas', () => {
    const unknown = pages.filter((page) => !(page.name in ON_THE_CANVAS)).map((page) => `${page.name} (${page.file})`);
    expect(unknown).toEqual([]);
  });

  it('the list holds no page the table no longer routes to', () => {
    const routed = new Set(pages.map((page) => page.name));
    expect(Object.keys(ON_THE_CANVAS).filter((name) => !routed.has(name))).toEqual([]);
  });

  it('no routed element wraps a page in a layout of the old Studio', () => {
    expect(app).not.toMatch(/IconRail|<PlatformLayout\b|<ProjectLayout\b|<AuthLayout\b/);
  });
});

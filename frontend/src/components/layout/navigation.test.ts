import { describe, test, expect } from 'vitest';
import { PROJECT_NAV, visibleNavItems, visibleProjectNav, visiblePlatformNav } from './navigation';

describe('project navigation', () => {
  test('the project home is the project, not its database', () => {
    const home = PROJECT_NAV.find((section) => section.key === 'home');
    expect(home?.label).toBe('Overview');
    expect(home?.to).toBe('');
  });

  test('Databases opens on the database overview', () => {
    const databases = PROJECT_NAV.find((section) => section.key === 'database');
    expect(databases?.children?.[0]).toMatchObject({ label: 'Overview', to: 'database/overview' });
  });

  test('Authentication lists Users and Settings, and no sessions page the server cannot serve', () => {
    const auth = PROJECT_NAV.find((section) => section.key === 'auth');
    expect(auth?.children?.map((child) => child.to)).toEqual(['auth/users', 'auth/settings']);
  });

  test('AI Tools opens the Connect your AI tool page', () => {
    const aiTools = PROJECT_NAV.find((section) => section.key === 'ai-tools');
    expect(aiTools).toMatchObject({ label: 'AI Tools', to: 'ai-tools' });
  });

  test('AI Tools is always listed', () => {
    const keys = visibleProjectNav({ appHosting: true }).map((section) => section.key);
    expect(keys).toContain('ai-tools');
  });

  // EXC-586: a MySQL project is backed up; snapshots and migrations stay Postgres pages.
  test('a MySQL project lists Backups and no other operation', () => {
    const operations = visibleProjectNav({ appHosting: true, postgres: false }).find((section) => section.key === 'operations');
    expect(operations).toBeDefined();
    expect(visibleNavItems(operations?.children ?? [], false, false).map((item) => item.label)).toEqual(['Backups']);
    expect(visibleNavItems(operations?.children ?? [], false, true).map((item) => item.label)).toEqual(['Backups', 'Snapshots', 'Migrations']);
  });

  // EXC-353: Sites follows the server's sites config, which is off unless Cloudflare is set up.
  test('Sites is listed only when the server reports sites', () => {
    const keys = (sites?: boolean) => visibleProjectNav({ appHosting: true, sites }).map((section) => section.key);
    expect(keys(undefined)).not.toContain('sites');
    expect(keys(false)).not.toContain('sites');
    expect(keys(true)).toContain('sites');
    expect(PROJECT_NAV.find((section) => section.key === 'sites')).toMatchObject({ label: 'Sites', to: 'sites' });
  });

  // EXC-570: edge functions sit in the project navigation unless the install runs no function runtime.
  test('Edge Functions is listed unless the server reports no function runtime', () => {
    const keys = (functions?: boolean) => visibleProjectNav({ appHosting: true, functions }).map((section) => section.key);
    expect(keys(undefined)).toContain('edge-functions');
    expect(keys(true)).toContain('edge-functions');
    expect(keys(false)).not.toContain('edge-functions');
    expect(PROJECT_NAV.find((section) => section.key === 'edge-functions')).toMatchObject({ label: 'Edge Functions', to: 'edge-functions' });
  });

  // EXC-654: Slow queries serves Postgres and MySQL alike.
  test('Slow queries is listed on either engine', () => {
    const monitoring = PROJECT_NAV.find((section) => section.key === 'monitoring');
    const labels = (postgres: boolean) => visibleNavItems(monitoring?.children ?? [], false, postgres, {}).map((item) => item.label);
    expect(labels(true)).toContain('Slow queries');
    expect(labels(false)).toEqual(['Metrics', 'Alerts', 'Logs', 'Slow queries', 'Requests']);
    expect(monitoring?.children?.find((item) => item.label === 'Slow queries')).toMatchObject({ to: 'monitoring/slow-queries' });
  });
  // EXC-739: Running queries ships dark and is PostgreSQL only.
  test('Running queries is listed only with its feature on, and never on a MySQL project', () => {
    const monitoring = PROJECT_NAV.find((section) => section.key === 'monitoring');
    const labels = (postgres: boolean, queryactivity?: boolean) =>
      visibleNavItems(monitoring?.children ?? [], false, postgres, { queryactivity }).map((item) => item.label);
    expect(labels(true)).not.toContain('Running queries');
    expect(labels(true, true)).toContain('Running queries');
    expect(labels(false, true)).not.toContain('Running queries');
  });
  // EXC-656: Requests serves Postgres and MySQL alike.
  test('Requests is listed on either engine', () => {
    const monitoring = PROJECT_NAV.find((section) => section.key === 'monitoring');
    const labels = (postgres: boolean) => visibleNavItems(monitoring?.children ?? [], false, postgres, {}).map((item) => item.label);
    expect(labels(true)).toContain('Requests');
    expect(labels(false)).toContain('Requests');
    expect(monitoring?.children?.find((item) => item.label === 'Requests')).toMatchObject({ to: 'monitoring/requests' });
  });
});

describe('platform navigation', () => {
  const labels = (isAdmin: boolean, selfHosted: boolean, hostmetrics?: boolean) =>
    visiblePlatformNav({ isAdmin, selfHosted, features: { hostmetrics } }).map((item) => item.label);

  // EXC-670: host monitoring ships dark and is for platform admins only.
  test('Host is listed only for platform admins with host metrics on', () => {
    expect(labels(true, true)).not.toContain('Host');
    expect(labels(true, true, false)).not.toContain('Host');
    expect(labels(false, true, true)).not.toContain('Host');
    expect(labels(true, true, true)).toContain('Host');
    expect(visiblePlatformNav({ isAdmin: true, selfHosted: true, features: { hostmetrics: true } }).find((item) => item.label === 'Host')).toMatchObject({ to: '/admin/host' });
  });

  test('organizations are a cloud page and Platform Admin an admin one', () => {
    expect(labels(false, true)).toEqual(['Dashboard', 'Projects', 'Provision', 'Access tokens']);
    expect(labels(true, false)).toEqual(['Dashboard', 'Organizations', 'Projects', 'Provision', 'Access tokens', 'Platform Admin']);
  });
});

describe('vault nav entry (EXC-761)', () => {
  const keys = (platformStaff: boolean) =>
    visibleProjectNav({ appHosting: true, platformStaff }).map((section) => section.key);

  test('is offered to platform staff only', () => {
    expect(keys(true)).toContain('vault');
    expect(keys(false)).not.toContain('vault');
  });
});

describe('advisors nav entry (EXC-902)', () => {
  const children = PROJECT_NAV.find((section) => section.key === 'database')?.children ?? [];
  const advisors = (canDevelop: boolean) =>
    visibleNavItems(children, false, true, {}, canDevelop).some((item) => item.to === 'database/advisors');

  test('a Developer sees it and a Viewer does not', () => {
    expect(advisors(true)).toBe(true);
    expect(advisors(false)).toBe(false);
  });
});

import { describe, test, expect } from 'vitest';
import { projectPages } from './useProjectPages';

const BASE = { appHosting: true, sites: true, postgres: true, platformStaff: true };
const labels = (pages: { label: string }[]) => pages.map((p) => p.label);

describe('project pages in the palette follow the navigation', () => {
  test('no Secrets (the vault) for anyone but platform staff and project admins', () => {
    expect(labels(projectPages('p1', { ...BASE, platformStaff: false }, false, {}))).not.toContain('Secrets');
    expect(labels(projectPages('p1', BASE, false, {}))).toContain('Secrets');
  });

  test('pages carry the v2 names, not Databases, Containers or Vault', () => {
    const pages = labels(projectPages('p1', BASE, false, {}));
    expect(pages).toContain('Database: Tables');
    expect(pages).toContain('Apps');
    for (const old of ['Databases: Tables', 'Containers', 'Vault']) expect(pages).not.toContain(old);
  });


  test('no capability section while its capability is off', () => {
    expect(labels(projectPages('p1', { ...BASE, sites: false }, false, {}))).not.toContain('Sites');
  });

  test('no Postgres-only page for a MySQL project', () => {
    const pages = labels(projectPages('p1', { ...BASE, postgres: false }, false, {}));
    expect(pages).not.toContain('Authentication: Users');
    expect(pages).not.toContain('Monitoring: Performance');
    expect(pages).toContain('Monitoring: Metrics');
  });

  test('no Storage where the server says the install has none', () => {
    expect(labels(projectPages('p1', { ...BASE, storage: false }, false, {}))).not.toContain('Storage');
    expect(labels(projectPages('p1', BASE, false, {}))).toContain('Storage');
  });

  test('Apps is marked Alpha and Edge Functions Beta, no other page is', () => {
    const pages = projectPages('p1', BASE, false, {});
    expect(pages.filter((p) => p.mark).map((p) => [p.label, p.mark])).toEqual([['Apps', 'alpha'], ['Edge Functions', 'beta']]);
    expect(labels(pages)).toContain('Database: Functions');
  });

  test('links point under the project', () => {
    expect(projectPages('p1', BASE, false, {}).find((p) => p.label === 'Settings')?.to).toBe('/project/p1/settings');
  });
});

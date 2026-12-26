import { describe, expect, test } from 'vitest';
import { canvasEdges, canvasNodes, edgePath, CARD_HEIGHT, CARD_WIDTH } from './canvasModel';
import type { ProjectServices } from './useProjectServices';
import type { App } from '../../../api/apps';

const app = (id: string, env: App['env'] = []): App => ({ id, name: id, env } as unknown as App);
const base: ProjectServices = {
  apps: [], sites: [], buckets: [], functions: [], appHosting: true, sitesOn: true,
  storageOffered: true, functionsOffered: false, canDevelop: true, canAdmin: true, loading: false, error: undefined,
};
const db = { projectId: 'p1' } as ProjectServices['database'];

describe('canvasNodes', () => {
  test('apps and sites on the left, the database in the middle, buckets and functions on the right', () => {
    const nodes = canvasNodes({
      ...base, database: db, apps: [app('api')], sites: [{ id: 'web', name: 'web' } as never],
      buckets: [{ id: 'b', name: 'avatars' } as never], functionsOffered: true,
    });
    const byKey = Object.fromEntries(nodes.map((n) => [n.key, n]));
    expect(byKey['app:api'].x).toBeLessThan(byKey.database.x);
    expect(byKey['site:web'].x).toBe(byKey['app:api'].x);
    expect(byKey['storage:avatars'].x).toBeGreaterThan(byKey.database.x);
    expect(byKey.functions.x).toBe(byKey['storage:avatars'].x);
  });

  test('functions whose list was refused get no place', () => {
    expect(canvasNodes({ ...base, functionsOffered: true, functionsUnlisted: true })).toHaveLength(0);
  });

  test('cards in one column never overlap', () => {
    const nodes = canvasNodes({ ...base, database: db, apps: [app('a'), app('b'), app('c')] });
    const left = nodes.filter((n) => n.service.kind === 'app').sort((a, b) => a.y - b.y);
    for (let i = 1; i < left.length; i++) expect(left[i].y - left[i - 1].y).toBeGreaterThanOrEqual(CARD_HEIGHT + 16);
  });

  test('a project with no database still lays out its apps', () => {
    expect(canvasNodes({ ...base, apps: [app('only')] })).toHaveLength(1);
  });
});

describe('canvasEdges', () => {
  test('an app that reads the database by reference gets an arrow to it, labelled with its variable', () => {
    const edges = canvasEdges({ ...base, database: db, apps: [app('api', [{ name: 'DATABASE_URL', kind: 'reference', reference: { variable: 'DATABASE_URL' } } as never])] });
    expect(edges).toEqual([{ from: 'app:api', to: 'database', label: 'DATABASE_URL' }]);
  });

  test('literals and secrets are not edges', () => {
    const edges = canvasEdges({ ...base, database: db, apps: [app('api', [{ name: 'DATABASE_URL', kind: 'literal', value: 'x' } as never, { name: 'S3_KEY', kind: 'secret' } as never])] });
    expect(edges).toEqual([]);
  });

  test('no database, no edge', () => {
    expect(canvasEdges({ ...base, apps: [app('api', [{ name: 'X', kind: 'reference', reference: { variable: 'DATABASE_URL' } } as never])] })).toEqual([]);
  });

  test('an app with several references to the database is one edge', () => {
    const refs = ['DATABASE_URL', 'READ_URL'].map((name) => ({ name, kind: 'reference', reference: { variable: 'DATABASE_URL' } }) as never);
    expect(canvasEdges({ ...base, database: db, apps: [app('api', refs)] })).toHaveLength(1);
  });
});

describe('edgePath', () => {
  test('runs from the right edge of the source to the left edge of the target', () => {
    const from = { key: 'a', service: { kind: 'app' as const, id: 'a' }, x: 100, y: 100 };
    const to = { key: 'database', service: { kind: 'database' as const }, x: 500, y: 300 };
    const d = edgePath(from, to);
    expect(d.startsWith(`M${100 + CARD_WIDTH} ${100 + CARD_HEIGHT / 2}`)).toBe(true);
    expect(d.endsWith(`V${300 + CARD_HEIGHT / 2}H500`)).toBe(true);
  });
});

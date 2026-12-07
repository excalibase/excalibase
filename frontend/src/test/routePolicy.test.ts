/// <reference types="node" />
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import { api } from '../api/client';
import { deleteEndUser, getEndUser, listEndUsers, resetEndUserMFA, setEndUserRole, updateEndUser } from '../api/endUsers';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// The server's route policy table is the list of routes it serves. A page that calls a path missing from it
// calls a route that does not exist, and no mocked browser test notices.
const POLICY_DIR = join(__dirname, '../../../server-go/internal/routepolicy');
const METHODS: Record<string, string> = { get: 'GET', post: 'POST', put: 'PUT', patch: 'PATCH', del: 'DELETE' };
const ROW = /Methods:\s*(\w+),\s*Pattern:\s*(?:"([^"]+)"|(\w+))/g;
// name = "/api/…" or name = otherName + "/…", inside or outside a const block.
const PATH_CONST = /^\s*(?:const\s+)?(\w+)\s*=\s*((?:\w+|"[^"]*")(?:\s*\+\s*(?:\w+|"[^"]*"))*)\s*$/gm;

interface Route { readonly method: string; readonly pattern: RegExp }

function policyRoutes(): Route[] {
  const sources = readdirSync(POLICY_DIR)
    .filter((name) => name.endsWith('.go') && !name.endsWith('_test.go'))
    .map((name) => ({ name, text: readFileSync(join(POLICY_DIR, name), 'utf8') }));
  // Rows may name a shared path constant instead of repeating the literal.
  const exprs = new Map(sources.flatMap(({ text }) => [...text.matchAll(PATH_CONST)].map(([, name, expr]) => [name, expr] as const)));
  const resolve = (name: string, seen: readonly string[] = []): string | undefined => {
    const expr = exprs.get(name);
    if (expr === undefined || seen.includes(name)) return undefined;
    const parts = expr.split('+').map((part) => part.trim())
      .map((part) => (part.startsWith('"') ? part.slice(1, -1) : resolve(part, [...seen, name])));
    return parts.every((part) => part !== undefined) ? parts.join('') : undefined;
  };
  return sources
    .filter(({ name }) => name.startsWith('routes_'))
    .flatMap(({ text }) => [...text.matchAll(ROW)])
    .filter(([, verb]) => verb in METHODS)
    .map(([, verb, literal, constant]) => {
      const pattern = literal ?? resolve(constant);
      if (pattern === undefined) throw new Error(`route row names unknown path constant ${constant}`);
      return [verb, pattern] as const;
    })
    .map(([verb, pattern]) => ({
      method: METHODS[verb],
      // {param} is one path segment; a trailing "/" or "/*" also matches what follows.
      pattern: new RegExp(`^${pattern.replace(/[.]/g, '\\.').replace(/\{[^}]+\}/g, '[^/]+').replace(/\/\*$/, '/.*')}$`),
    }));
}

type Call = readonly [method: string, url: string];

function recorded(): Call[] {
  const calls: Call[] = [];
  for (const [method, mock] of [['GET', api.get], ['POST', api.post], ['PUT', api.put], ['PATCH', api.patch], ['DELETE', api.delete]] as const) {
    for (const [url] of vi.mocked(mock).mock.calls) calls.push([method, `/api${String(url)}`]);
  }
  return calls;
}

describe('the route policy reader', () => {
  test('finds the project routes, so an empty table cannot make the checks below pass', () => {
    const routes = policyRoutes();
    expect(routes.length).toBeGreaterThan(50);
    expect(routes.some((route) => route.method === 'DELETE' && route.pattern.test('/api/projects/p1/end-users/7'))).toBe(true);
  });

  test('does not know the project auth routes the old Users and Sessions pages called', () => {
    const routes = policyRoutes();
    for (const [method, url] of [['GET', '/api/projects/p1/auth/users'], ['PATCH', '/api/projects/p1/auth/users/3'], ['GET', '/api/projects/p1/auth/sessions']]) {
      expect(routes.some((route) => route.method === method && route.pattern.test(url))).toBe(false);
    }
  });
});

describe('end-user calls', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    for (const mock of [api.get, api.post, api.put, api.patch, api.delete]) vi.mocked(mock).mockResolvedValue({ data: {} } as never);
  });

  test('every request the end-user client makes is a route the server serves', async () => {
    await listEndUsers('p1', { limit: 10 });
    await getEndUser('p1', 7);
    await updateEndUser('p1', 7, { fullName: 'A' });
    await deleteEndUser('p1', 7);
    await resetEndUserMFA('p1', 7);
    await setEndUserRole('p1', 7, { role: 'editor' });
    const calls = recorded();
    expect(calls).toHaveLength(6);
    const routes = policyRoutes();
    const unknown = calls.filter(([method, url]) => !routes.some((route) => route.method === method && route.pattern.test(url)));
    expect(unknown).toEqual([]);
  });
});

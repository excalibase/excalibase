/// <reference types="node" />
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import { api } from '../api/client';
import * as iam from '../api/iam';
import { deleteEndUser, getEndUser, listEndUsers, resetEndUserMFA, setEndUserRole, updateEndUser } from '../api/endUsers';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// The server's route policy table is the list of routes it serves. A page that calls a path missing from it
// calls a route that does not exist, and no mocked browser test notices.
const POLICY_DIR = join(__dirname, '../../../server-go/internal/routepolicy');
// A Go string expression: "literal", name, or a + chain of both.
const EXPR = String.raw`(?:\w+|"[^"]*")(?:\s*\+\s*(?:\w+|"[^"]*"))*`;
// A table row. Rows a helper function builds (`return Row{ Methods: []string{method}, … }`) are not table rows.
const ROW = new RegExp(String.raw`(?<!Row)\{\s*Methods:\s*(\w+),\s*Pattern:\s*(${EXPR})\s*,`, 'g');
// Every row literal, table or helper; the helpers are counted apart and subtracted.
const ROW_LITERAL = /\{\s*Methods:/g;
const HELPER_ROW = /Row\{\s*Methods:/g;
const PATH_CONST = new RegExp(String.raw`^\s*(?:const\s+)?(\w+)\s*=\s*(${EXPR})\s*$`, 'gm');
const VERB_VAR = /^\s*(\w+)\s*=\s*\[\]string\{([^}]*)\}/gm;

interface Route { readonly method: string; readonly pattern: RegExp }

interface PolicySource { readonly name: string; readonly text: string }

function policySources(): PolicySource[] {
  return readdirSync(POLICY_DIR)
    .filter((name) => name.endsWith('.go') && !name.endsWith('_test.go'))
    .map((name) => ({ name, text: readFileSync(join(POLICY_DIR, name), 'utf8') }));
}

// get = []string{http.MethodGet}, getHead = []string{http.MethodGet, http.MethodHead}, anyVerb = []string{MethodAll}
function verbSets(sources: readonly PolicySource[]): Map<string, readonly string[]> {
  return new Map(sources.flatMap(({ text }) => [...text.matchAll(VERB_VAR)].map(([, name, body]) => [
    name,
    body.split(',').map((item) => item.trim()).filter(Boolean)
      .map((item) => (item === 'MethodAll' ? '*' : item.replace(/^http\.Method/, '').toUpperCase())),
  ] as const)));
}

function pathResolver(sources: readonly PolicySource[]): (expr: string) => string {
  const exprs = new Map(sources.flatMap(({ text }) => [...text.matchAll(PATH_CONST)].map(([, name, expr]) => [name, expr] as const)));
  const evaluate = (expr: string, seen: readonly string[]): string => expr.split('+').map((part) => part.trim())
    .map((part) => {
      if (part.startsWith('"')) return part.slice(1, -1);
      const named = exprs.get(part);
      if (named === undefined || seen.includes(part)) throw new Error(`route row names unknown path constant ${part}`);
      return evaluate(named, [...seen, part]);
    })
    .join('');
  return (expr) => evaluate(expr, []);
}

function policyRows(): { readonly rows: readonly (readonly [readonly string[], string])[]; readonly tableRows: number } {
  const sources = policySources();
  const verbs = verbSets(sources);
  const resolve = pathResolver(sources);
  const routeFiles = sources.filter(({ name }) => name.startsWith('routes_'));
  const rows = routeFiles.flatMap(({ text }) => [...text.matchAll(ROW)]).map(([, verb, expr]) => {
    const methods = verbs.get(verb);
    if (methods === undefined) throw new Error(`route row names unknown method set ${verb}`);
    return [methods, resolve(expr)] as const;
  });
  const count = (pattern: RegExp): number => routeFiles.reduce((sum, { text }) => sum + [...text.matchAll(pattern)].length, 0);
  const tableRows = count(ROW_LITERAL) - count(HELPER_ROW);
  return { rows, tableRows };
}

function policyRoutes(): Route[] {
  return policyRows().rows.flatMap(([methods, pattern]) => methods.map((method) => ({
    method,
    // {param} is one path segment; a trailing "/" or "/*" also matches what follows.
    pattern: new RegExp(`^${pattern.replace(/[.]/g, '\\.').replace(/\{[^}]+\}/g, '[^/]+').replace(/\/\*$/, '/.*')}$`),
  })));
}

function serves(routes: readonly Route[], method: string, url: string): boolean {
  return routes.some((route) => (route.method === method || route.method === '*') && route.pattern.test(url));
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
  test('reads every table row, so a row it cannot parse cannot hide', () => {
    const { rows, tableRows } = policyRows();
    expect(rows).toHaveLength(tableRows);
  });

  test('resolves rows built from a shared path and a suffix', () => {
    const routes = policyRoutes();
    expect(serves(routes, 'GET', '/api/projects/p1/end-users/7')).toBe(true);
    // A row whose { opens on its own line.
    expect(serves(routes, 'GET', '/api/schema/p1/query')).toBe(true);
    expect(serves(routes, 'PUT', '/api/projects/p1/apps/a1/git')).toBe(true);
    expect(serves(routes, 'PUT', '/api/projects/p1/apps/a1/')).toBe(false);
    // anyVerb rows (MethodAll) serve every method.
    expect(routes.some((route) => route.method === '*')).toBe(true);
  });

  test('finds the project routes, so an empty table cannot make the checks below pass', () => {
    const routes = policyRoutes();
    expect(routes.length).toBeGreaterThan(50);
    expect(serves(routes, 'DELETE', '/api/projects/p1/end-users/7')).toBe(true);
  });

  test('does not know the project auth routes the old Users and Sessions pages called', () => {
    const routes = policyRoutes();
    for (const [method, url] of [['GET', '/api/projects/p1/auth/users'], ['PATCH', '/api/projects/p1/auth/users/3'], ['GET', '/api/projects/p1/auth/sessions']]) {
      expect(serves(routes, method, url)).toBe(false);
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
    const unknown = calls.filter(([method, url]) => !serves(routes, method, url));
    expect(unknown).toEqual([]);
  });
});

describe('iam calls', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    for (const mock of [api.get, api.post, api.put, api.patch, api.delete]) vi.mocked(mock).mockResolvedValue({ data: {} } as never);
  });

  test('every request the iam client makes is a route the server serves', async () => {
    const doc = { version: 1, statements: [] };
    const change = { policy: 'Viewer', scope: '*' };
    await Promise.allSettled([
      iam.listPolicies('o1'), iam.createPolicy('o1', 'n', doc), iam.editPolicy('o1', 'p1', 'n', doc), iam.deletePolicy('o1', 'p1'),
      iam.listHolders('o1', 'p1'), iam.listMemberPolicies('o1', 'u1'), iam.attachMemberPolicy('o1', 'u1', change, 'viewer'), iam.detachMemberPolicy('o1', 'u1', change, 'viewer'),
      iam.listAccounts('o1'), iam.createAccount('o1', 'ci'), iam.disableAccount('o1', 'sa1'), iam.enableAccount('o1', 'sa1'), iam.deleteAccount('o1', 'sa1'),
      iam.listAccountKeys('o1', 'sa1'), iam.createAccountKey('o1', 'sa1', {}), iam.revokeAccountKey('o1', 'sa1', 'k1'),
      iam.listAccountPolicies('o1', 'sa1'), iam.attachAccountPolicy('o1', 'sa1', change), iam.detachAccountPolicy('o1', 'sa1', change),
    ]);
    const calls = recorded().map(([method, url]) => [method, url.split('?')[0]] as const);
    expect(calls).toHaveLength(19);
    const routes = policyRoutes();
    expect(calls.filter(([method, url]) => !serves(routes, method, url))).toEqual([]);
  });
});

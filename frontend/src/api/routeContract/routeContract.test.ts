// @vitest-environment node
import { readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import ts from 'typescript';
import { describe, expect, test } from 'vitest';
import { calledRoutes, PARAM, type Call } from './calledRoutes';

const SRC = resolve(__dirname, '../..');
// Written by server-go/internal/routepolicy/studio_routes_test.go.
const ROUTES = resolve(SRC, '../../shared-fixtures/api-routes.txt');

const routes = readFileSync(ROUTES, 'utf8').trim().split('\n').map((line) => {
  const [method, pattern] = line.split(' ');
  return { method, segments: pattern.replace(/(.)\/$/, '$1').split('/') };
});

// A Studio path is relative to /api, the client's base.
function served({ method, path }: Pick<Call, 'method' | 'path'>): boolean {
  const asked = `/api${path}`.split('/');
  return routes.some((route) => {
    if (route.method !== method) return false;
    const wildcard = route.segments.at(-1) === '*';
    const fixed = wildcard ? route.segments.slice(0, -1) : route.segments;
    if (wildcard ? asked.length <= fixed.length : asked.length !== fixed.length) return false;
    return fixed.every((segment, i) => segment.startsWith('{') || segment === asked[i]);
  });
}

// Calls to routes the server does not have, each with why it is left. Remove the
// line when the call is fixed; a line that no longer matches a call fails.
const KNOWN_MISSING = [
  // useConfigureBackup: no page uses it; the server's route is .../backup/schedule.
  `POST /provision/${PARAM}/backup/configure`,
  // tusUpload: the server names the whole address of a resumable upload in its Location header.
  `PATCH ${PARAM}`,
];

const sources = readdirSync(SRC, { recursive: true, encoding: 'utf8' })
  .filter((file) => /\.tsx?$/.test(file) && !/\.(test|d)\.tsx?$/.test(file))
  .map((file) => resolve(SRC, file))
  // Test helpers hand api.get to their mocks; they ask the server for nothing.
  .filter((file) => !/from 'vitest'/.test(readFileSync(file, 'utf8')));

const calls = calledRoutes(sources, {
  target: ts.ScriptTarget.ES2022,
  module: ts.ModuleKind.ESNext,
  moduleResolution: ts.ModuleResolutionKind.Bundler,
  jsx: ts.JsxEmit.ReactJSX,
  strict: true,
  noEmit: true,
});

describe('every API path Studio calls is a route of the server', () => {
  test('the reader finds the calls, through helpers and literal unions too', () => {
    const found = new Set(calls.map((c) => `${c.method} ${c.path}`));
    expect(found).toContain(`POST /provision/${PARAM}/slow-queries/enable`);
    expect(found).toContain(`POST /provision/${PARAM}/slow-queries/reset`);
    expect(found).toContain(`GET /provision/${PARAM}/slow-queries`);
    expect(new Set(calls.map((c) => c.where)).size).toBeGreaterThan(400);
  });

  test('a path with no route is caught, by path or by method', () => {
    expect(served({ method: 'POST', path: `/provision/${PARAM}/performance/enable` })).toBe(false);
    expect(served({ method: 'GET', path: `/provision/${PARAM}/slow-queries/enable` })).toBe(false);
    expect(served({ method: 'POST', path: `/provision/${PARAM}/slow-queries/enable` })).toBe(true);
  });

  test('no call asks for a route the server does not have', () => {
    const missing = calls
      .filter((call) => !served(call) && !KNOWN_MISSING.includes(`${call.method} ${call.path}`))
      .map((c) => `${c.method} ${c.path}  (${c.where})`);
    expect([...new Set(missing)].sort((a, b) => a.localeCompare(b))).toEqual([]);
  });

  test('every line left as known is still a call with no route', () => {
    const stale = KNOWN_MISSING.filter((known) => !calls.some((c) => `${c.method} ${c.path}` === known && !served(c)));
    expect(stale).toEqual([]);
  });
});

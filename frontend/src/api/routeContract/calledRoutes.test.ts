// @vitest-environment node
import { resolve } from 'node:path';
import ts from 'typescript';
import { describe, expect, test } from 'vitest';
import { calledRoutes, normalise, PARAM } from './calledRoutes';

const CLIENT = resolve(__dirname, '../client.ts');
const SAMPLE = resolve(__dirname, 'sample.ts');

// Reads a source that exists only here, next to a stand-in for the client.
function read(body: string): string[] {
  const files: Record<string, string> = {
    [CLIENT]: 'export const api: any = {};',
    [SAMPLE]: `import { api } from '../client';\n${body}`,
  };
  const options = { module: ts.ModuleKind.ESNext, moduleResolution: ts.ModuleResolutionKind.Bundler, noLib: true };
  const host = ts.createCompilerHost(options);
  const fromDisk = host.getSourceFile.bind(host);
  host.fileExists = (file) => file in files;
  host.getSourceFile = (file, language) =>
    file in files ? ts.createSourceFile(file, files[file], language, true) : fromDisk(file, language);
  return calledRoutes(Object.keys(files), options, host).map((c) => `${c.method} ${c.path}`).sort((a, b) => a.localeCompare(b));
}

describe('reading the paths Studio calls', () => {
  test('an id, a query string and a trailing slash', () => {
    expect(read('export const f = (id: string) => api.get(`/provision/${id}/backup/list/?limit=${id}`);'))
      .toEqual([`GET /provision/${PARAM}/backup/list`]);
  });

  test('a path built by a helper, with each value a union allows', () => {
    expect(read(`const base = (p: string) => \`/provision/\${p}/slow-queries\`;
      export const f = (p: string, action: 'reset' | 'enable') => api.post(\`\${base(p)}/\${action}\`);`))
      .toEqual([`POST /provision/${PARAM}/slow-queries/enable`, `POST /provision/${PARAM}/slow-queries/reset`]);
  });

  test("a helper's parameter is what its callers pass", () => {
    expect(read(`const page = (name: string) => api.get(\`/admin/attention/\${name}\`);
      export const a = () => page('suspensions'); export const b = () => page('failed-projects');`))
      .toEqual(['GET /admin/attention/failed-projects', 'GET /admin/attention/suspensions']);
  });

  test("an id that defaults to '' is still an id", () => {
    expect(read("const idOf = (v?: string) => v ?? ''; export const f = (v?: string) => api.get(`/alerts/project/${idOf(v)}`);"))
      .toEqual([`GET /alerts/project/${PARAM}`]);
  });

  test('what cannot be read is reported as a path no route has', () => {
    expect(read('export const f = (url: string) => api.delete(url); export const g = api.post; export const h = () => api.request({});'))
      .toEqual([`DELETE ${PARAM}`, `POST ${PARAM}`, `REQUEST ${PARAM}`]);
  });

  test('a query string glued on at run time is not part of the path', () => {
    expect(normalise(`/audit/logs${PARAM}`)).toBe('/audit/logs');
    expect(normalise(`/provision/${PARAM}/`)).toBe(`/provision/${PARAM}`);
  });
});

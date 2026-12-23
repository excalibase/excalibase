import { describe, test, expect } from 'vitest';
import { parsePolicyText, resourceOptions } from './policyDocument';
import type { ProjectContainer } from '../../api/projectContainers';

const text = (value: unknown) => JSON.stringify(value);
const statement = { effect: 'allow', actions: ['app:Get'], resources: ['*'] };

describe('parsePolicyText', () => {
  test('reads a document the visual tab can show, keeping every field', () => {
    const document = { version: 1, statements: [statement, { effect: 'deny', actions: [], resources: [] }] };
    expect(parsePolicyText(text(document))).toEqual({ ok: true, value: document });
  });

  test.each([
    ['not JSON', '{', 'not valid JSON'],
    ['not an object', '[]', 'an object'],
    ['a field the form cannot show', text({ version: 1, statements: [], note: 'x' }), '"note"'],
    ['no version', text({ statements: [] }), '"version"'],
    ['statements that are not a list', text({ version: 1, statements: {} }), '"statements"'],
    ['a statement that is not an object', text({ version: 1, statements: [1] }), 'statement 1'],
    ['a statement field the form cannot show', text({ version: 1, statements: [{ ...statement, sid: 'a' }] }), '"sid"'],
    ['an unknown effect', text({ version: 1, statements: [{ ...statement, effect: 'maybe' }] }), '"effect"'],
    ['actions that are not strings', text({ version: 1, statements: [{ ...statement, actions: [1] }] }), '"actions"'],
    ['resources that are not a list', text({ version: 1, statements: [{ ...statement, resources: '*' }] }), '"resources"'],
  ])('refuses %s, naming what it is', (_case, input, part) => {
    const parsed = parsePolicyText(input);
    expect(parsed.ok).toBe(false);
    expect(parsed.ok ? '' : parsed.error).toContain(part);
  });
});

const container = (id: string, name: string, services: ProjectContainer['services']): ProjectContainer =>
  ({ id, orgId: 'o1', name, status: 'ACTIVE', namespace: 'n', createdAt: '', services });

describe('resourceOptions', () => {
  test('offers everything, each project, what is in it, its database and what runs on it', () => {
    const shop = container('prj-a', 'Shop', [
      { kind: 'database', id: 'proj-1', name: 'main', status: '' },
      { kind: 'app', id: 'web', name: 'storefront', status: '' },
    ]);
    expect(resourceOptions([shop]).map((option) => option.value)).toEqual([
      '*', 'project/prj-a', 'project/prj-a/*', 'project/prj-a/database/proj-1', 'project/prj-a/database/proj-1/*',
      'project/prj-a/database/proj-1/app/web',
    ]);
  });

  test('names no app under a project whose database it cannot tell', () => {
    const two = container('prj-b', 'Two', [
      { kind: 'database', id: 'proj-1', name: 'a', status: '' },
      { kind: 'database', id: 'proj-2', name: 'b', status: '' },
      { kind: 'app', id: 'web', name: 'storefront', status: '' },
    ]);
    expect(resourceOptions([two]).some((option) => option.value.endsWith('/app/web'))).toBe(false);
  });
});

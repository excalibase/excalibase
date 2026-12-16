import { describe, expect, test } from 'vitest';
import type { App, EnvVar } from '../../../../api/apps';
import { describeVariables, editVariable, removeVariable, addVariable } from './variableEdits';

const app = (env: EnvVar[]): App => ({
  id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1', env, port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 3, createdAt: '', updatedAt: '',
});

const REF: EnvVar = { name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'main', variable: 'DATABASE_URL' } };
const SECRET: EnvVar = { name: 'API_KEY', kind: 'secret', secret: { path: 'p', key: 'API_KEY' } };
const PLAIN: EnvVar = { name: 'LOG_LEVEL', kind: 'literal', value: 'info' };

describe('describeVariables', () => {
  test('shows a reference by what it points at, a secret masked, a plain value as is', () => {
    expect(describeVariables([REF, SECRET, PLAIN])).toEqual([
      { name: 'DATABASE_URL', kind: 'Reference', value: 'Reference: main → DATABASE_URL' },
      { name: 'API_KEY', kind: 'Secret', value: '••••••••' },
      { name: 'LOG_LEVEL', kind: 'Plain', value: 'info' },
    ]);
  });

  test('a plain value hidden from the role says so', () => {
    expect(describeVariables([{ name: 'X', kind: 'literal' }])[0].value).toBe('Hidden for your role');
  });
});

describe('addVariable', () => {
  test('a new secret travels as a secret value and is not in the env list', () => {
    const result = addVariable(app([PLAIN]), { name: 'TOKEN_1', kind: 'secret', value: 's3cret' }, 'main');
    if (!('submission' in result)) throw new Error('expected a submission');
    expect(result.submission.secrets).toEqual([{ name: 'TOKEN_1', value: 's3cret' }]);
    expect(result.submission.input.env.map((e) => e.name)).toEqual(['LOG_LEVEL']);
  });

  test('a plain value goes in the env list', () => {
    const result = addVariable(app([]), { name: 'REGION', kind: 'literal', value: 'eu' }, 'main');
    if (!('submission' in result)) throw new Error('expected a submission');
    expect(result.submission.input.env).toEqual([{ name: 'REGION', kind: 'literal', value: 'eu' }]);
  });

  test('a reference points at the database and variable chosen', () => {
    const result = addVariable(app([]), { name: 'PGHOST', kind: 'reference', variable: 'PGHOST' }, 'main');
    if (!('submission' in result)) throw new Error('expected a submission');
    expect(result.submission.input.env[0]).toEqual({ name: 'PGHOST', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'main', variable: 'PGHOST' } });
  });

  test('refuses a credential-looking name as a plain value, a repeat name, and an empty secret', () => {
    expect(addVariable(app([]), { name: 'DB_PASSWORD', kind: 'literal', value: 'x' }, 'main')).toMatchObject({ error: expect.stringMatching(/credential/) });
    expect(addVariable(app([PLAIN]), { name: 'LOG_LEVEL', kind: 'literal', value: 'x' }, 'main')).toMatchObject({ error: expect.stringMatching(/used twice/) });
    expect(addVariable(app([]), { name: 'TOKEN', kind: 'secret', value: '' }, 'main')).toMatchObject({ error: expect.stringMatching(/secret value/) });
    expect(addVariable(app([]), { name: '1bad', kind: 'literal', value: 'x' }, 'main')).toMatchObject({ error: expect.stringMatching(/not a valid name/) });
  });

  test('still works when another field of the app would not pass the form (an image without a tag)', () => {
    const old = { ...app([]), image: 'nginx' };
    expect(addVariable(old, { name: 'A', kind: 'literal', value: '1' }, 'main')).toHaveProperty('submission');
  });
});

describe('editVariable', () => {
  test('changes the value of the variable with that name, whatever its position', () => {
    const result = editVariable(app([PLAIN, SECRET]), 'LOG_LEVEL', { kind: 'literal', value: 'debug' }, 'main');
    if (!('submission' in result)) throw new Error('expected a submission');
    expect(result.submission.input.env.find((e) => e.name === 'LOG_LEVEL')?.value).toBe('debug');
  });

  test('replacing a secret sends the new value and keeps the stored one otherwise', () => {
    const replaced = editVariable(app([SECRET]), 'API_KEY', { kind: 'secret', value: 'new' }, 'main');
    if (!('submission' in replaced)) throw new Error('expected a submission');
    expect(replaced.submission.secrets).toEqual([{ name: 'API_KEY', value: 'new' }]);
    const kept = editVariable(app([SECRET]), 'API_KEY', { kind: 'secret', value: '' }, 'main');
    if (!('submission' in kept)) throw new Error('expected a submission');
    expect(kept.submission.secrets).toEqual([]);
    expect(kept.submission.input.env).toEqual([{ name: 'API_KEY', kind: 'secret', secret: SECRET.secret }]);
  });

  test('a name that is gone is reported, not guessed', () => {
    expect(editVariable(app([PLAIN]), 'GONE', { kind: 'literal', value: 'x' }, 'main')).toMatchObject({ error: expect.stringMatching(/no longer/) });
  });
});

describe('removeVariable', () => {
  test('drops only the named variable', () => {
    const result = removeVariable(app([REF, PLAIN, SECRET]), 'LOG_LEVEL', 'main');
    if (!('submission' in result)) throw new Error('expected a submission');
    expect(result.submission.input.env.map((e) => e.name)).toEqual(['DATABASE_URL', 'API_KEY']);
  });
});

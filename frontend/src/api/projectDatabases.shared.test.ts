import { describe, test, expect } from 'vitest';
import { choicesOf, databasesOf, referenceName } from './projectDatabases';
import type { ContainerService } from './projectContainers';
import type { DatabaseInstance } from '../types';

const service = (id: string, name: string) => ({ kind: 'database', id, name, status: 'ACTIVE' }) as ContainerService;
const instance = (projectId: string, databaseName: string) => ({ projectId, databaseName }) as DatabaseInstance;

// EXC-1185: the same rule the server resolves a reference by.
describe('references to the databases of a project', () => {
  const services = [service('proj-1', 'shop'), service('proj-2', 'ledger'), service('proj-3', 'events')];
  const instances = [instance('proj-1', 'app'), instance('proj-2', 'app'), instance('proj-3', 'events')];

  test('a unique name is referred to by it; a shared one by id, except the first database for its own apps', () => {
    expect(databasesOf(services, instances).map((database) => database.ref)).toEqual(['app', 'proj-2', 'events']);
  });

  test('apps of another database than the first name the first by its id', () => {
    const databases = databasesOf(services, instances);
    expect(referenceName(databases, 'proj-1', 'proj-2')).toBe('proj-1');
    expect(referenceName(databases, 'proj-3', 'proj-2')).toBe('events');
  });

  test('a database still starting has no reference', () => {
    expect(databasesOf(services, [instances[0]!])[1]!.ref).toBe('');
  });

  test('the form of an app offers each built database once, told apart, and none still building', () => {
    const building = { ...service('proj-3', 'events'), status: 'PROVISIONING' };
    const choices = choicesOf(databasesOf([services[0]!, services[1]!, building], instances), 'proj-1');
    expect(choices).toEqual({
      refs: ['app', 'proj-2'],
      shared: { app: { name: 'shop', databaseName: 'app' }, 'proj-2': { name: 'ledger', databaseName: 'app' } },
      own: 'app',
    });
  });
});

import { describe, expect, test } from 'vitest';
import { addChoices, addSearch, continueRoute, parseAddState, unavailableReason } from './addModel';
import type { ProjectServices } from '../useProjectServices';

const services = (over: Partial<ProjectServices> = {}): ProjectServices => ({
  project: { projectId: 'p1', noDatabase: true, canAddDatabase: true } as never,
  database: undefined, apps: [], sites: [], buckets: [], functions: [],
  appHosting: true, sitesOn: true, storageOffered: true, functionsOffered: true, canDevelop: true, canAdmin: true, loading: false, error: null, ...over,
});
const kinds = (s: ProjectServices) => addChoices(s).map((choice) => choice.kind);

describe('addChoices', () => {
  test('offers everything the install and the caller allow, in the canvas order', () => {
    expect(kinds(services())).toEqual(['database', 'app', 'site', 'functions', 'storage']);
  });
  test('no database option once the project has one', () => {
    expect(kinds(services({ project: { projectId: 'p1', noDatabase: false } as never }))).not.toContain('database');
  });
  test('no database option for a caller who cannot add one', () => {
    expect(kinds(services({ project: { projectId: 'p1', noDatabase: true, canAddDatabase: false } as never }))).not.toContain('database');
  });
  test('no app, site, function or storage when the install does not offer them', () => {
    expect(kinds(services({ appHosting: false, sitesOn: false, functionsOffered: false, storageOffered: false }))).toEqual(['database']);
  });
  test('a Viewer may add nothing, and an old create link says which role is needed', () => {
    const viewer = services({ canDevelop: false, canAdmin: false });
    expect(kinds(viewer)).toEqual([]);
    expect(unavailableReason('app', viewer)).toEqual({ testId: 'add-service-not-allowed', text: 'Adding a service needs the Developer role or above on this project.' });
  });
  test('a project scheduled for deletion offers nothing, and an old create link says why', () => {
    const project = { projectId: 'p1', noDatabase: true, canAddDatabase: true };
    const leaving = services({ project: { ...project, status: 'PENDING_DELETION' } as never });
    expect(kinds(leaving)).toEqual([]);
    for (const kind of ['database', 'app', 'site', 'functions', 'storage', 'sibling'] as const) {
      expect(unavailableReason(kind, leaving)?.text).toMatch(/scheduled for deletion.*Cancel the deletion first/);
    }
    expect(kinds(services({ project: { ...project, status: 'ACTIVE' } as never }))).toEqual(['database', 'app', 'site', 'functions', 'storage']);
  });
  test('a Developer adds services but not the database', () => {
    expect(kinds(services({ canAdmin: false }))).toEqual(['app', 'site', 'functions', 'storage']);
  });
  test('each choice says how it continues', () => {
    const by = Object.fromEntries(addChoices(services()).map((c) => [c.kind, c.cta]));
    expect(by).toEqual({ database: 'Create database', app: 'Continue', site: 'Continue', functions: 'Continue', storage: 'Create bucket' });
  });
});

describe('add state in the URL', () => {
  test('reads the kind and the step', () => {
    expect(parseAddState(new URLSearchParams('add=app&step=2'))).toEqual({ kind: 'app', step: 2 });
    expect(parseAddState(new URLSearchParams('add=database'))).toEqual({ kind: 'database', step: 1 });
  });
  test('an unknown kind or no kind is closed', () => {
    expect(parseAddState(new URLSearchParams('add=nope'))).toEqual({ kind: null, step: 1 });
    expect(parseAddState(new URLSearchParams(''))).toEqual({ kind: null, step: 1 });
  });
  test('step 2 belongs only to an app', () => {
    expect(parseAddState(new URLSearchParams('add=database&step=2')).step).toBe(1);
  });
  test('writes the state and keeps the rest of the query', () => {
    expect(addSearch(new URLSearchParams('service=app:api&tab=logs'), 'app', 2).toString()).toBe('service=app%3Aapi&tab=logs&add=app&step=2');
    expect(addSearch(new URLSearchParams('add=app&step=2&tab=logs'), null, 1).toString()).toBe('tab=logs');
  });
});

describe('continueRoute', () => {
  test('a site and functions continue on their own pages', () => {
    expect(continueRoute('site', 'p1')).toBe('/project/p1/sites/new');
    expect(continueRoute('functions', 'p1')).toBe('/project/p1/edge-functions');
  });
  test('the rest are made in the dialog', () => {
    expect(continueRoute('database', 'p1')).toBeNull();
    expect(continueRoute('app', 'p1')).toBeNull();
    expect(continueRoute('storage', 'p1')).toBeNull();
  });
});

describe('unavailableReason', () => {
  test('nothing to say for a service that can be added', () => {
    expect(unavailableReason('database', services())).toBeNull();
    expect(unavailableReason('app', services())).toBeNull();
  });
  test('a project that already has a database', () => {
    expect(unavailableReason('database', services({ project: { projectId: 'p1', noDatabase: false } as never }))).toEqual({ testId: 'add-database-has-one', text: 'This project already has a database.' });
  });
  test('a caller who cannot add a database', () => {
    expect(unavailableReason('database', services({ project: { projectId: 'p1', noDatabase: true, canAddDatabase: false } as never }))).toEqual({ testId: 'add-database-not-allowed', text: 'This project has no database. Only an org admin or owner can add one.' });
  });
  test('app hosting off', () => {
    expect(unavailableReason('app', services({ appHosting: false }))).toEqual({ testId: 'containers-unavailable', text: 'Containers are not available here. An administrator can turn app hosting on.' });
  });
  test('sites, functions and storage the install does not offer', () => {
    expect(unavailableReason('site', services({ sitesOn: false }))?.testId).toBe('add-service-unavailable');
    expect(unavailableReason('functions', services({ functionsOffered: false }))?.testId).toBe('add-service-unavailable');
    expect(unavailableReason('storage', services({ storageOffered: false }))?.testId).toBe('add-service-unavailable');
  });
});

describe('another database in a project that has one (EXC-1214)', () => {
  const holding = (over: Partial<ProjectServices> = {}) => services({
    project: { projectId: 'p1', noDatabase: false } as never, database: { projectId: 'p1' } as never, containerId: 'prj-1', ...over,
  });

  test('an org admin is offered it, last, and it continues on the project page that adds databases', () => {
    expect(kinds(holding())).toEqual(['app', 'site', 'functions', 'storage', 'sibling']);
    expect(addChoices(holding()).at(-1)).toMatchObject({ label: 'Another database', cta: 'Continue' });
    expect(continueRoute('sibling', 'p1', 'prj-1')).toBe('/projects/prj-1?add=database');
  });

  test('a Developer is not offered it', () => {
    expect(kinds(holding({ canAdmin: false }))).not.toContain('sibling');
  });

  test('it is not offered where the project that would hold it is not known', () => {
    expect(kinds(holding({ containerId: undefined }))).not.toContain('sibling');
  });

  test('a project without a database is offered its first one, not another', () => {
    expect(kinds(services({ containerId: 'prj-1' }))).not.toContain('sibling');
  });
});

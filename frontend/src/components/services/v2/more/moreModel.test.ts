import { describe, expect, test } from 'vitest';
import { MORE_VIEWS, moreEntries, moreSearch, parseMoreView } from './moreModel';

describe('the More tab model', () => {
  test('names every database page the panel took over', () => {
    expect(MORE_VIEWS.map((v) => v.key).sort()).toEqual([
      'advisors', 'documents', 'extensions', 'functions', 'indexes', 'migrations', 'mongo-users', 'rls', 'roles', 'snapshots', 'triggers', 'types',
    ]);
  });

  test('reads the view from the URL and falls back to the first one', () => {
    expect(parseMoreView(new URLSearchParams('view=roles'))).toBe('roles');
    expect(parseMoreView(new URLSearchParams('view=nope'))).toBe('indexes');
    expect(parseMoreView(new URLSearchParams(''))).toBe('indexes');
  });

  test('keeps the other parameters when the view changes', () => {
    const next = moreSearch(new URLSearchParams('service=database&tab=more&view=roles&x=1'), 'rls');
    expect(next.get('view')).toBe('rls');
    expect(next.get('tab')).toBe('more');
    expect(next.get('x')).toBe('1');
  });

  test('a MySQL project is offered only what works there', () => {
    const keys = moreEntries({ mysql: true, documentDb: false }).map((e) => e.key);
    expect(keys.sort()).toEqual(['advisors', 'functions', 'indexes']);
  });

  test('the Mongo pages are listed only for a DocumentDB project', () => {
    const plain = moreEntries({ mysql: false, documentDb: false }).map((e) => e.key);
    const doc = moreEntries({ mysql: false, documentDb: true }).map((e) => e.key);
    expect(plain).not.toContain('documents');
    expect(plain).not.toContain('mongo-users');
    expect(doc).toEqual(expect.arrayContaining(['documents', 'mongo-users']));
  });
});

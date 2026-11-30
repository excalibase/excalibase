import { describe, test, expect, beforeEach } from 'vitest';
import { loadHistory, loadTabs, quoteName, saveHistory, saveTabs, selectAllFrom } from './sqlStorage';
import { clearSqlEditorState } from '../../../utils/sqlEditorStorage';

const tab = (content: string) => [{ id: '1', title: 'Query 1', content, result: null }];

describe('quoteName', () => {
  test('a Postgres name is double-quoted and an embedded quote is doubled', () => {
    expect(quoteName('users', false)).toBe('"users"');
    expect(quoteName('a"b', false)).toBe('"a""b"');
  });

  test('a MySQL name is backtick-quoted and an embedded backtick is doubled', () => {
    expect(quoteName('users', true)).toBe('`users`');
    expect(quoteName('a`b', true)).toBe('`a``b`');
  });

  test('the other engine quote is left alone', () => {
    expect(quoteName('a`b', false)).toBe('"a`b"');
    expect(quoteName('a"b', true)).toBe('`a"b`');
  });

  test('a select carries the quoted name', () => {
    expect(selectAllFrom('a"b', false)).toBe('SELECT * FROM "a""b" LIMIT 100;');
  });
});

describe('editor storage scope', () => {
  const alice = { userId: 'u1', projectId: 'p1' };
  beforeEach(() => localStorage.clear());

  test('tabs and history are kept per person and per project', () => {
    saveTabs(alice, tab('SELECT 1'));
    saveHistory(alice, ['SELECT 1']);
    expect(loadTabs(alice)[0].content).toBe('SELECT 1');
    expect(loadHistory(alice)).toEqual(['SELECT 1']);
    for (const other of [{ userId: 'u2', projectId: 'p1' }, { userId: 'u1', projectId: 'p2' }]) {
      expect(loadTabs(other)[0].content).toBe('SELECT * FROM users;');
      expect(loadHistory(other)).toEqual([]);
    }
  });

  test('the old global keys are never read', () => {
    localStorage.setItem('sql_editor_tabs', JSON.stringify(tab('SELECT secret')));
    localStorage.setItem('sql_editor_history', JSON.stringify(['SELECT secret']));
    expect(loadTabs(alice)[0].content).toBe('SELECT * FROM users;');
    expect(loadHistory(alice)).toEqual([]);
  });

  test('signing out drops every scoped key and the old global ones', () => {
    saveTabs(alice, tab('SELECT 1'));
    saveHistory({ userId: 'u2', projectId: 'p9' }, ['SELECT 2']);
    localStorage.setItem('sql_editor_tabs', '[]');
    localStorage.setItem('sql_editor_history', '[]');
    localStorage.setItem('theme', 'dark');
    clearSqlEditorState();
    expect(Object.keys(localStorage)).toEqual(['theme']);
  });
});

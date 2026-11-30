import { describe, test, expect, beforeEach } from 'vitest';
import { api } from './client';
import { sqlHistoryKey, sqlTabsKey } from '../utils/sqlEditorStorage';

const visitKeys = () => Object.keys(localStorage).filter((key) => key.startsWith('studio.recentlyVisited'));

type Rejected = (error: unknown) => Promise<unknown>;
const onError = (): Rejected => (api.interceptors.response as unknown as { handlers: { rejected: Rejected }[] }).handlers[0].rejected;

beforeEach(() => {
  localStorage.clear();
  globalThis.history.pushState({}, '', '/login');
});

describe('a session that expired (401)', () => {
  test('forgets the profile and the visited pages, so the next person does not see them', async () => {
    localStorage.setItem('auth_user', '{"id":"u1"}');
    localStorage.setItem('studio.recentlyVisited.u1', '["/account/tokens"]');
    await expect(onError()({ response: { status: 401, headers: {} } })).rejects.toBeDefined();
    expect(localStorage.getItem('auth_user')).toBeNull();
    expect(visitKeys()).toEqual([]);
  });

  test('a function\'s own 401 changes nothing', async () => {
    localStorage.setItem('studio.recentlyVisited.u1', '["/orgs"]');
    await expect(onError()({ response: { status: 401, headers: { 'x-excalibase-function-response': '1' } } })).rejects.toBeDefined();
    expect(visitKeys()).toEqual(['studio.recentlyVisited.u1']);
  });

  test('forgets the SQL editor tabs and history, scoped or not, so the next person does not see them', async () => {
    localStorage.setItem(sqlTabsKey('u1', 'p1'), '[{"content":"SELECT secret"}]');
    localStorage.setItem(sqlHistoryKey('u1', 'p1'), '["SELECT secret"]');
    localStorage.setItem('sql_editor_tabs', '[]');
    localStorage.setItem('sql_editor_history', '[]');
    localStorage.setItem('theme', 'dark');
    await expect(onError()({ response: { status: 401, headers: {} } })).rejects.toBeDefined();
    expect(Object.keys(localStorage).filter((key) => key.includes('sql_editor'))).toEqual([]);
    expect(localStorage.getItem('theme')).toBe('dark');
  });

  test("a function's own 401 leaves the SQL editor state alone", async () => {
    localStorage.setItem(sqlTabsKey('u1', 'p1'), '[]');
    await expect(onError()({ response: { status: 401, headers: { 'x-excalibase-function-response': '1' } } })).rejects.toBeDefined();
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1'))).toBe('[]');
  });
});

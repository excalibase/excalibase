import { describe, test, expect, beforeEach, vi } from 'vitest';
import { useAuthStore } from './auth-store';
import { api } from '../api/client';
import { sqlTabsKey } from '../utils/sqlEditorStorage';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

describe('auth store and the SQL editor state', () => {
  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem(sqlTabsKey('u1', 'p1'), '[]');
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
  });

  test('logout forgets the editor tabs', async () => {
    vi.mocked(api.post).mockResolvedValue({} as never);
    await useAuthStore.getState().logout();
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1'))).toBeNull();
  });

  test('a failed logout call still forgets them', async () => {
    vi.mocked(api.post).mockRejectedValue(new Error('offline'));
    await useAuthStore.getState().logout();
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1'))).toBeNull();
  });

  test('clearing the session forgets them', () => {
    useAuthStore.getState().clearAuth();
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1'))).toBeNull();
  });
});

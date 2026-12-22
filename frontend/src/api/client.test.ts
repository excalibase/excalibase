import { describe, test, expect, beforeEach, vi } from 'vitest';
import type { InternalAxiosRequestConfig } from 'axios';

describe('Studio API client', () => {
  beforeEach(() => {
    vi.resetModules();
    localStorage.clear();
  });

  test('never attaches a stored token: the httpOnly cookie is the only credential', async () => {
    localStorage.setItem('auth_token', 'stale-token');
    const { api } = await import('./client');
    let sent: InternalAxiosRequestConfig | undefined;
    await api.get('/auth/me', {
      adapter: async (config) => {
        sent = config;
        return { data: {}, status: 200, statusText: 'OK', headers: {}, config };
      },
    });
    expect(sent?.headers.Authorization).toBeUndefined();
    expect(sent?.withCredentials).toBe(true);
  });

  // EXC-555: invoking a user's function that answers 401 signed the
  // developer out of Studio. Only Studio's own 401 means the session ended.
  async function answer401(headers: Record<string, string>) {
    const { api } = await import('./client');
    localStorage.setItem('auth_user', '{"id":"u1"}');
    window.history.pushState({}, '', '/project/p1/edge-functions');
    await api
      .post('/projects/p1/functions/deny/invoke', '', {
        adapter: async (config) =>
          Promise.reject(Object.assign(new Error('401'), {
            config,
            response: { data: 'nope', status: 401, statusText: '', headers, config },
          })),
      })
      .catch(() => undefined);
  }

  test("a function's own 401 leaves the Studio session alone", async () => {
    await answer401({ 'x-excalibase-function-response': '1' });
    expect(localStorage.getItem('auth_user')).not.toBeNull();
    expect(window.location.pathname).toBe('/project/p1/edge-functions');
  });

  test("Studio's own 401 still ends the session", async () => {
    await answer401({});
    expect(localStorage.getItem('auth_user')).toBeNull();
  });

  // EXC-14: a wrong second-step code after a provider sign-in answers 401 on /oauth/complete;
  // sending the person to /login would throw away the interim cookie and the page they are typing on.
  test.each(['/login', '/setup', '/oauth/complete', '/account/delete/scheduled', '/account/delete/cancel', '/account/delete/confirm', '/account/delete/now'])('a 401 on %s does not send the person to /login', async (page) => {
    const real = window.location;
    const fake = { pathname: page, href: page };
    Object.defineProperty(window, 'location', { value: fake, writable: true, configurable: true });
    try {
      const { api } = await import('./client');
      await api
        .post('/auth/login/mfa', '', {
          adapter: async (config) =>
            Promise.reject(Object.assign(new Error('401'), {
              config,
              response: { data: 'nope', status: 401, statusText: '', headers: {}, config },
            })),
        })
        .catch(() => undefined);
      expect(fake.href).toBe(page);
    } finally {
      Object.defineProperty(window, 'location', { value: real, writable: true, configurable: true });
    }
  });

  test('a token left in storage by an older Studio is purged on load', async () => {
    localStorage.setItem('auth_token', 'stale-token');
    await import('../stores/auth-store');
    expect(localStorage.getItem('auth_token')).toBeNull();
  });

  // EXC-990: platform staff without two-step sign-in are held at enrolment; any refusal that says so turns the gate on.
  test.each([
    [{ code: 'mfa_enrollment_required' }, true],
    [{ error: 'insufficient permissions' }, false],
  ])('a 403 with %o sets the enrolment gate to %s', async (data, held) => {
    const { api } = await import('./client');
    const { useSecondStepGate } = await import('../stores/second-step-gate');
    useSecondStepGate.getState().setRequired(false);
    await api
      .get('/orgs', {
        adapter: async (config) =>
          Promise.reject(Object.assign(new Error('403'), {
            config,
            response: { data, status: 403, statusText: '', headers: {}, config },
          })),
      })
      .catch(() => undefined);
    expect(useSecondStepGate.getState().required).toBe(held);
  });
});

import axios from 'axios';
import { API_BASE } from './base';
import { DEFAULT_TIMEOUT_MS, timeoutFor } from './requestLimits';
import { clearVisits } from '../utils/visitStorage';
import { clearSqlEditorState } from '../utils/sqlEditorStorage';
import { SECOND_STEP_ENROLMENT_REQUIRED, useSecondStepGate } from '../stores/second-step-gate';

// The httpOnly `__Host-excali_session` cookie set on /api/auth/login is Studio's only
// credential; no script can read it. withCredentials lets the browser send it
// when the API is on another origin in development.
export const api = axios.create({
  baseURL: API_BASE,
  timeout: DEFAULT_TIMEOUT_MS,
  withCredentials: true,
  headers: {
    'Content-Type': 'application/json',
  },
});

// A route the server works on for longer gets longer; a limit the caller named stays.
api.interceptors.request.use((config) => {
  if (config.timeout !== DEFAULT_TIMEOUT_MS) return config;
  return { ...config, timeout: timeoutFor(config.method ?? 'get', config.url ?? '') };
});

const ACCOUNT_DELETION_PAGES = ['/account/delete/scheduled', '/account/delete/cancel', '/account/delete/confirm', '/account/delete/now'];

// 401 → drop the cached profile and send the user to sign in. Clearing the
// cookie is the server's job (logout, or the cookie's own expiry).
api.interceptors.response.use(
  (response) => response,
  (error) => {
    // A user function's own 401, relayed by invoke, is its answer, not ours.
    const fromFunction = error.response?.headers?.['x-excalibase-function-response'] === '1';
    if (error.response?.status === 403 && !fromFunction && error.response.data?.code === SECOND_STEP_ENROLMENT_REQUIRED) {
      useSecondStepGate.getState().setRequired(true);
    }
    if (error.response?.status === 401 && !fromFunction) {
      localStorage.removeItem('auth_user');
      clearVisits();
      clearSqlEditorState();
      // /setup signs a sealed vault's admin in itself (EXC-579); /login would
      // bounce straight back there while the vault is sealed.
      // The account-deletion pages (EXC-989) say themselves what to do next: a deletion has just ended the session.
      const signsInItself = ['/login', '/register', '/setup', '/oauth/complete', ...ACCOUNT_DELETION_PAGES].includes(globalThis.location.pathname);
      if (!signsInItself) {
        globalThis.location.href = '/login';
      }
    }
    return Promise.reject(error);
  }
);

import { describe, expect, test } from 'vitest';
import { AxiosError, type InternalAxiosRequestConfig } from 'axios';
import { api } from './client';
import { timeoutFor, DEFAULT_TIMEOUT_MS } from './requestLimits';
import { serverErrorMessage } from '../utils/serverError';
import { apiErrorMessage } from './apps';

// The timeout the request leaves with, read by standing in for the network.
async function sentWith(method: string, url: string, timeout?: number): Promise<number | undefined> {
  let seen: InternalAxiosRequestConfig | undefined;
  await api.request({ method, url, timeout, adapter: async (config) => { seen = config; return { data: {}, status: 200, statusText: 'OK', headers: {}, config }; } });
  return seen?.timeout;
}

describe('the client gives each request its own limit', () => {
  test('a long route waits longer, an ordinary one the default', async () => {
    expect(await sentWith('post', '/provision/p1/upgrade')).toBe(timeoutFor('post', '/provision/p1/upgrade'));
    expect(await sentWith('post', '/schema/p1/query')).toBe(DEFAULT_TIMEOUT_MS);
  });

  test('a caller that named a limit keeps it', async () => {
    expect(await sentWith('post', '/provision/p1/upgrade', 5000)).toBe(5000);
  });
});

describe('a browser-side stop', () => {
  // What axios itself raises when its timer fires.
  async function timedOut(): Promise<unknown> {
    return api.get('/schema/p1/query', { adapter: async (config) => { throw new AxiosError('timeout of 135000ms exceeded', 'ECONNABORTED', config); } }).catch((e: unknown) => e);
  }

  test('says the request took too long, not that the server could not be reached', async () => {
    const error = await timedOut();
    for (const said of [serverErrorMessage(error, 'The query could not run'), apiErrorMessage(error, 'The query could not run')]) {
      expect(said).toContain('took too long');
      expect(said).toContain('may still be running');
      expect(said).not.toContain('could not be reached');
    }
  });

  test('a network failure still says the server could not be reached', () => {
    const error = new AxiosError('Network Error', 'ERR_NETWORK');
    expect(serverErrorMessage(error, 'The query could not run')).toBe('The query could not run: the server could not be reached.');
  });
});

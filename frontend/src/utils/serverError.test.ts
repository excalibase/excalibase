import { describe, test, expect } from 'vitest';
import { AxiosError, AxiosHeaders } from 'axios';
import { serverErrorCode, serverErrorMessage } from './serverError';

describe('serverErrorCode', () => {
  test('reads the code a refusal carries', () => {
    expect(serverErrorCode(axiosFailure(409, { error: 'full', code: 'project_limit_reached' }))).toBe('project_limit_reached');
  });

  test('is undefined without one', () => {
    expect(serverErrorCode(axiosFailure(409, { error: 'full' }))).toBeUndefined();
    expect(serverErrorCode(axiosFailure(undefined))).toBeUndefined();
    expect(serverErrorCode(new Error('boom'))).toBeUndefined();
  });
});

function axiosFailure(status: number | undefined, data?: unknown): AxiosError {
  const config = { headers: new AxiosHeaders() };
  const response = status === undefined ? undefined : { status, statusText: '', headers: {}, config, data };
  return new AxiosError(`Request failed with status code ${status}`, 'ERR_BAD_RESPONSE', config, {}, response as never);
}

describe('serverErrorMessage', () => {
  test("shows the server's own reason", () => {
    expect(serverErrorMessage(axiosFailure(400, { error: 'project name must be 100 characters or fewer', status: 400 }), 'Could not create the project'))
      .toBe('project name must be 100 characters or fewer');
  });

  test('says a role refusal in plain words, never the bare word', () => {
    for (const reason of ['forbidden', 'insufficient project role', 'insufficient permissions', 'insufficient org role']) {
      expect(serverErrorMessage(axiosFailure(403, { error: reason }), 'The list could not be read'))
        .toBe('Your role does not allow this. An organization Admin can change your role.');
    }
  });

  test('keeps any other 403 reason, and the same word on another status', () => {
    expect(serverErrorMessage(axiosFailure(403, { error: 'cross-origin request refused' }), 'x')).toBe('cross-origin request refused');
    expect(serverErrorMessage(axiosFailure(409, { error: 'forbidden' }), 'x')).toBe('forbidden');
  });

  test('never shows axios\'s "Request failed with status code" text', () => {
    for (const status of [400, 404, 409, 500, 502]) {
      expect(serverErrorMessage(axiosFailure(status, ''), 'Could not save')).not.toMatch(/Request failed with status code/);
    }
  });

  test('a server error without a reason says the server failed, with the action', () => {
    expect(serverErrorMessage(axiosFailure(502, '<html>Bad Gateway</html>'), 'Could not save'))
      .toBe('Could not save: the server hit an error. Try again in a moment.');
  });

  test('a fallback that is already a sentence is not glued into a second one', () => {
    const fallback = 'Nothing was changed; try again in a moment.';
    expect(serverErrorMessage(axiosFailure(502, ''), fallback))
      .toBe('The server hit an error. Nothing was changed; try again in a moment.');
    expect(serverErrorMessage(axiosFailure(undefined), fallback))
      .toBe('The server could not be reached. Nothing was changed; try again in a moment.');
    const slow = new AxiosError('timeout of 10ms exceeded', 'ECONNABORTED');
    expect(serverErrorMessage(slow, fallback))
      .toBe('The request took too long. It may still be running, so check before you try again.');
  });

  test('a refusal without a reason falls back to the action', () => {
    expect(serverErrorMessage(axiosFailure(403, {}), 'Could not save')).toBe('Could not save');
  });

  test('no response at all means the server could not be reached', () => {
    expect(serverErrorMessage(axiosFailure(undefined), 'Could not save')).toBe('Could not save: the server could not be reached.');
  });

  test('our own errors keep their message', () => {
    expect(serverErrorMessage(new Error('Pick a PostgreSQL version first'), 'Could not save')).toBe('Pick a PostgreSQL version first');
  });

  test('anything else gets the fallback', () => {
    expect(serverErrorMessage('boom', 'Could not save')).toBe('Could not save');
    expect(serverErrorMessage(undefined, 'Could not save')).toBe('Could not save');
  });

  test('a JSON-looking reason is never shown raw', () => {
    expect(serverErrorMessage(axiosFailure(500, { error: { nested: true } }), 'Could not save'))
      .toBe('Could not save: the server hit an error. Try again in a moment.');
  });
});

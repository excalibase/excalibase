import { describe, expect, test } from 'vitest';
import { initialValues, validateAppForm } from './appFormModel';
import { plainFailureReason, readOnlyFilesystemHint } from './appCopy';

describe('words that say what to change', () => {
  const redis = { ...initialValues(), name: 'cache', image: 'redis:7.4' };

  test('an internal port that is the HTTP port', () => {
    expect(validateAppForm({ ...redis, port: '6379', internalPorts: '6379' }, 1).internalPorts).toBe(
      "Port 6379 is already the HTTP port. If the app serves no web pages, choose Internal service as its kind. The project's other apps reach it once the private network is on, in the project's settings. Otherwise choose another internal port.",
    );
  });

  test('another internal port beside the HTTP port is fine', () => {
    expect(validateAppForm({ ...redis, internalPorts: '6379' }, 1).internalPorts).toBeUndefined();
  });

  test('a write into read-only files', () => {
    expect(readOnlyFilesystemHint('EROFS: read-only file system')).toMatch(
      /when it starts cannot run here\. Use another image, or build your own from it that writes those files to \/tmp or to its disk\.$/,
    );
  });

  test('a reason with a hint is shown as the server wrote it', () => {
    const said = 'Your app did not start: it keeps crashing. Check its logs. Its log shows a connection that failed.';
    expect(plainFailureReason(said)).toBe(said);
  });
});

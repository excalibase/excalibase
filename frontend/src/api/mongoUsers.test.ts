import { describe, expect, test } from 'vitest';
import { mongoUserUri } from './mongoUsers';

describe('mongoUserUri', () => {
  // A driver resends a write after a lost connection and the gateway does not
  // notice the repeat.
  test('turns automatic write retries off', () => {
    expect(mongoUserUri('app', 'p@ss', 'db.example.test', 27017, true)).toBe(
      'mongodb://app:p%40ss@db.example.test:27017/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false',
    );
  });
});

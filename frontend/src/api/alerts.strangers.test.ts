import { describe, expect, it } from 'vitest';
import { alertName } from './alerts';

describe('alertName', () => {
  it('files a database filled by connections that never sign in under Connections', () => {
    expect(alertName('connectionsHeldByStrangers')).toBe('Connections');
  });
});

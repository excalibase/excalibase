import { describe, expect, it } from 'vitest';
import { keyErrorText } from './accessKeys';

const LOST = 'the connection to the database was lost; if you were changing something, check whether the change was applied before repeating it';

// EXC-1447: a key may have been saved before the break, so nothing here says to try again.
describe('keyErrorText over a broken platform database', () => {
  it('shows the sentence the server sent', () => {
    const broken = { response: { status: 503, data: { code: 'unavailable', error: LOST } } };
    expect(keyErrorText(broken, 'Could not create the key')).toBe(LOST);
  });

  it('keeps its own words for another 503', () => {
    for (const data of [{ error: 'access keys are not configured' }, undefined]) {
      expect(keyErrorText({ response: { status: 503, data } }, 'Could not create the key'))
        .toBe('Access keys are unavailable on this server right now. Try again later.');
    }
  });
});

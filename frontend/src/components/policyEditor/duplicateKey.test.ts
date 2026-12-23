import { describe, expect, test } from 'vitest';
import { duplicateKey } from './duplicateKey';

describe('duplicateKey', () => {
  test.each([
    ['{"a":1,"a":2}', 'a'],
    ['{"statements":[],"version":1,"statements" : []}', 'statements'],
    ['{"x":[{"effect":"deny","effect":"allow"}]}', 'effect'],
    ['{"a":1,"\\u0061":2}', 'a'],
    ['{"a":{"b":1},"a":1}', 'a'],
  ])('finds the key written twice in %s', (text, key) => {
    expect(duplicateKey(text)).toBe(key);
  });

  test.each(['{}', '{"a":{"a":1}}', '[{"a":1},{"a":2}]', '{"a":"b","b":"a: {"}', '{"a":["a","a"]}', '{"a\\"":1,"a":2}'])('passes %s', (text) => {
    expect(duplicateKey(text)).toBeNull();
  });
});

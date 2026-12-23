import { describe, expect, test } from 'vitest';
import { validateBoolExpText } from './permissionRules';

// "Without any checks" ({}) is the only way to write a rule that matches every row (EXC-1140).
describe('a rule that could match every row', () => {
  test.each([
    '{"_and":[]}', '{"_and":[{"_and":[]}]}', '{"_or":[{"id":{"_eq":1}},{"_and":[]}]}', '{"_not":{}}',
    '{"_or":[{"id":{"_eq":1}},{}]}', '{"id":{"_nin":[]}}', '{"X-Excalibase-Role":{"_nin":[]}}',
    '{"_not":{"id":{"_in":[]}}}', '{"name":{"_like":"%"}}', '{"_not":{"name":{"_nlike":"%%"}}}',
    '{"_exists":{"_table":"public.t","_where":{"_and":[]}}}',
  ])('refuses %s', (text) => {
    expect(validateBoolExpText(text).error).toMatch(/every row|Without any checks/);
  });

  test.each(['{}', '{"_or":[]}', '{"author":{}}', '{"_and":[{"id":{"_eq":1}},{"author":{}}]}', '{"_exists":{"_table":"public.t","_where":{}}}', '{"_not":{"_exists":{"_table":"public.t","_where":{}}}}', '{"id":{"_eq":1}}', '{"id":{"_in":[]}}', '{"author":{"id":{"_eq":1}}}', '{"name":{"_like":"a%"}}'])('takes %s', (text) => {
    expect(validateBoolExpText(text).error).toBeNull();
  });

  test('refuses a whole number too large to keep, which JSON would round to another', () => {
    expect(validateBoolExpText('{"id":{"_eq":12345678901234567}}').error).toContain('too large');
    expect(validateBoolExpText('{"id":{"_eq":"12345678901234567"}}').error).toBeNull();
    expect(validateBoolExpText('{"price":{"_eq":1.5}}').error).toBeNull();
  });
});

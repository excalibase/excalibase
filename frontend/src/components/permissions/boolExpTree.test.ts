import { describe, expect, test } from 'vitest';
import { formatTree, parseTree, type Tree } from './boolExpTree';

const roundTrip = (text: string) => {
  const parsed = parseTree(text);
  if (!parsed.ok) throw new Error(parsed.error);
  return formatTree(parsed.value);
};

describe('parseTree and formatTree', () => {
  test.each([
    ['nothing chosen', ''],
    ['no checks', '{}'],
    ['one comparison', '{"owner_id":{"_eq":"X-Excalibase-User-Id"}}'],
    ['a number', '{"total":{"_gt":10}}'],
    ['a boolean', '{"paid":{"_eq":true}}'],
    ['text that looks like a number', '{"code":{"_eq":"10"}}'],
    ['a list', '{"state":{"_in":["a","b"]}}'],
    ['a list from the session', '{"team":{"_in":"X-Excalibase-Teams"}}'],
    ['is null', '{"deleted_at":{"_is_null":true}}'],
    ['a session variable compared', '{"X-Excalibase-Aal":{"_eq":"aal2"}}'],
    ['nested groups', '{"_or":[{"a":{"_eq":1}},{"_and":[{"b":{"_lt":2}},{"c":{"_like":"x%"}}]}]}'],
    ['a nested group of one', '{"_or":[{"_and":[{"a":{"_eq":1}}]}]}'],
    ['an empty or', '{"_or":[]}'],
  ])('keeps %s as it was', (_case, text) => {
    const back = roundTrip(text);
    expect(back === '' ? back : JSON.parse(back)).toEqual(text === '' ? text : JSON.parse(text));
  });

  test('several columns in one object, which the server reads as AND, are shown as an AND group', () => {
    expect(JSON.parse(roundTrip('{"a":{"_eq":1},"b":{"_eq":2,"_neq":3}}'))).toEqual({
      _and: [{ a: { _eq: 1 } }, { b: { _eq: 2 } }, { b: { _neq: 3 } }],
    });
  });

  test.each([
    ['not JSON', '{', 'not valid JSON'],
    ['not an object', '[1]', 'object'],
    ['_not', '{"_not":{"a":{"_eq":1}}}', '_not'],
    ['_exists', '{"_exists":{"_table":"public.t","_where":{}}}', '_exists'],
    ['a relationship', '{"author":{"name":{"_eq":"a"}}}', 'author'],
    ['an unknown operator', '{"a":{"_eq":1,"_regex":"x"}}', 'a'],
    ['a value the form has no field for', '{"a":{"_eq":{"b":1}}}', 'a'],
    ['a mixed list', '{"a":{"_in":["x",1]}}', 'a'],
    ['a list item with a comma', '{"a":{"_in":["x,y"]}}', 'a'],
    ['a number too large to keep exactly', '{"a":{"_eq":12345678901234567890}}', 'a'],
    ['a null', '{"a":{"_eq":null}}', 'a'],
    ['a group that is not a list', '{"_and":{}}', '_and'],
  ])('leaves %s to the JSON tab, saying what it is', (_case, text, part) => {
    const parsed = parseTree(text);
    expect(parsed.ok).toBe(false);
    expect(parsed.ok ? '' : parsed.error).toContain(part);
  });

  test('removing every condition leaves nothing chosen, never "every row"', () => {
    const emptied: Tree = { kind: 'rules', root: { type: 'group', join: '_and', items: [] } };
    expect(formatTree(emptied)).toBe('');
  });
});

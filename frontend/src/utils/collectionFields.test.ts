import { describe, expect, test } from 'vitest';
import { canBeDeclared, proposeFields } from './collectionFields';

const oid = { $oid: '65f000000000000000000001' };

describe('fields proposed from a sample', () => {
  test('scalar types come from the sample, the id type from _id', () => {
    const got = proposeFields([{
      _id: oid, title: 'a', qty: { $numberInt: '2' }, big: { $numberLong: '3' }, price: { $numberDouble: '1.5' },
      done: true, at: { $date: { $numberLong: '0' } }, ref: oid,
    }]);
    expect(got.idType).toBe('objectId');
    expect(got.fields.map((f) => `${f.name}:${f.type}`)).toEqual(
      ['title:string', 'qty:int', 'big:long', 'price:double', 'done:boolean', 'at:datetime', 'ref:objectId']);
    expect(got.fields.every((f) => f.shown)).toBe(true);
  });

  test('a secret-sounding name is proposed hidden', () => {
    const got = proposeFields([{ _id: 'u1', passwordHash: 'x', apiKey: 'y', resetToken: 'z', ssn: '1', title: 't' }]);
    expect(got.idType).toBe('string');
    expect(got.fields.filter((f) => f.shown).map((f) => f.name)).toEqual(['title']);
    expect(got.fields.filter((f) => f.sensitive)).toHaveLength(4);
  });

  test('nested values, arrays, nulls, odd names and mixed types cannot be declared and say why', () => {
    const got = proposeFields([
      { _id: oid, address: { city: 'x' }, tags: ['a'], gone: null, when: { $timestamp: { t: 1, i: 1 } }, 'first-name': 'n', mixed: 'a', id: 'x' },
      { _id: oid, mixed: { $numberInt: '1' } },
    ]);
    expect(got.fields).toEqual([]);
    expect(got.skipped.map((s) => s.name).sort()).toEqual(['address', 'first-name', 'gone', 'id', 'mixed', 'tags', 'when']);
  });

  test('a decimal is a number, and a field empty in some documents is still proposed', () => {
    const got = proposeFields([{ _id: oid, price: { $numberDecimal: '1.5' }, note: null }, { _id: oid, note: 'hello' }]);
    expect(got.fields.map((f) => `${f.name}:${f.type}`)).toEqual(['price:double', 'note:string']);
  });

  test('secret names are matched as words', () => {
    const names = ['pwd', 'iban', 'userPin', 'card_number', 'creditCard', 'otpCode', 'passwordhash', 'API_KEY', 'compass', 'cardinality', 'adoptOption', 'hashtags', 'opinion', 'passenger'];
    const got = proposeFields([Object.fromEntries(names.map((n) => [n, 'x']))]);
    expect(got.fields.filter((f) => f.shown).map((f) => f.name)).toEqual(['compass', 'cardinality', 'adoptOption', 'hashtags', 'opinion', 'passenger']);
  });

  test('an empty collection proposes nothing', () => {
    expect(proposeFields([])).toEqual({ idType: 'objectId', fields: [], skipped: [] });
  });

  test('of 500 fields only 200 start ticked', () => {
    const document = Object.fromEntries(Array.from({ length: 500 }, (_, i) => [`f${i}`, 'x']));
    const got = proposeFields([document]);
    expect(got.fields).toHaveLength(500);
    expect(got.fields.filter((f) => f.shown)).toHaveLength(200);
  });

  test('names the declaration accepts', () => {
    expect(canBeDeclared('orderItems_2')).toBe(true);
    for (const name of ['order-items', '2orders', '_x', 'a b', 'é', 'a'.repeat(64), '']) expect(canBeDeclared(name)).toBe(false);
  });
});

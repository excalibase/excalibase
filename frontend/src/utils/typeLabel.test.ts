import { describe, expect, test } from 'vitest';
import { typeLabel } from './typeLabel';

describe('typeLabel', () => {
  test.each([
    // MySQL's column_type already carries what was declared (EXC-1104).
    ['varchar(40)', 40, 'varchar(40)'],
    ['char(36)', 36, 'char(36)'],
    ['varbinary(16)', 16, 'varbinary(16)'],
    ["enum('a','b')", 1, "enum('a','b')"],
    ["set('a','b')", 3, "set('a','b')"],
    // MySQL reports a length for these that nobody declared.
    ['tinytext', 255, 'tinytext'],
    ['text', 65535, 'text'],
    ['longblob', 4294967295, 'longblob'],
    ['int unsigned', null, 'int unsigned'],
    // Postgres' data_type has no length, so it is appended.
    ['character varying', 40, 'character varying(40)'],
    ['character', 2, 'character(2)'],
    ['bit varying', 8, 'bit varying(8)'],
    ['varchar', 40, 'varchar(40)'],
    ['text', null, 'text'],
  ])('%s with length %s reads %s', (dataType, characterMaximumLength, expected) => {
    expect(typeLabel({ dataType, characterMaximumLength })).toBe(expected);
  });
});

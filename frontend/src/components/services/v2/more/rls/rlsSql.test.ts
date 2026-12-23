import { describe, expect, test } from 'vitest';
import { formatSql, parseSql } from './rlsSql';

const through = (sql: string) => {
  const parsed = parseSql(sql);
  return parsed ? formatSql(parsed) : null;
};

describe('parseSql and formatSql', () => {
  test.each([
    '',
    '"owner_id" = 42',
    '"total" >= -1.5',
    '"state" <> \'it\'\'s\'',
    '"paid" = true',
    '"owner" = current_user',
    '"tenant" = current_setting(\'request.tenant\', true)',
    '"deleted_at" IS NULL',
    '"deleted_at" IS NOT NULL',
    '"state" IN (\'a\', \'b\')',
    '"name" LIKE \'x%\'',
    '"a" = 1 AND "b" = 2',
    '"a" = 1 OR ("b" = 2 AND "c" = 3)',
    '("a" = 1 OR "b" = 2)',
    '"odd""name" = 1',
  ])('writes %j back as it was', (sql) => {
    expect(through(sql)).toBe(sql);
  });

  test('reads what a person types without quotes, and quotes it when the builder writes', () => {
    expect(through('owner_id = 42 and state != \'x\'')).toBe('"owner_id" = 42 AND "state" <> \'x\'');
  });

  test.each([
    'owner_id = auth_uid()',
    '"a" = 1 AND "b" = 2 OR "c" = 3',
    'EXISTS (SELECT 1 FROM t)',
    '"a" = "b"',
    '"a" = 1 +',
    '"a" = 1 "b" = 2',
    '("a" = 1',
    '"a" IN ()',
    'NOT "a" = 1',
    '"a" = \'open',
    'current_setting(\'x\') = \'1\'',
    'true',
  ])('leaves %j to the text box', (sql) => {
    expect(parseSql(sql)).toBeNull();
  });
});

// Read as a column name, a word Postgres reserves would be written back in quotes and the policy would
// compare something else (EXC-1140).
describe('a reserved word', () => {
  test.each(['session_user', 'user', 'current_user', 'current_role', 'current_date', 'current_time', 'current_timestamp',
    'localtime', 'localtimestamp', 'current_catalog', 'current_schema', 'system_user', 'SESSION_USER', 'null', 'all', 'case', 'order'])('%s on the left stays text', (word) => {
    expect(parseSql(`${word} = 'alice'`)).toBeNull();
  });

  test.each(['session_user', 'user', 'current_role', 'current_date'])('%s on the right stays text', (word) => {
    expect(parseSql(`"owner" = ${word}`)).toBeNull();
  });

  test('in double quotes is a column like any other', () => {
    expect(through('"user" = \'alice\'')).toBe('"user" = \'alice\'');
  });
});

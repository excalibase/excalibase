import { describe, expect, test } from 'vitest';
import { runsOutsideTransaction } from './sqlOutsideTransaction';

describe('runsOutsideTransaction', () => {
  test.each([
    'CREATE INDEX CONCURRENTLY i ON t (a)',
    'create unique index concurrently i on t (a);',
    'CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON t (a)',
    'DROP INDEX CONCURRENTLY i',
    'REINDEX INDEX CONCURRENTLY i',
    'REINDEX (VERBOSE) TABLE CONCURRENTLY t',
    'REFRESH MATERIALIZED VIEW CONCURRENTLY v',
    'ALTER TABLE p DETACH PARTITION p1 CONCURRENTLY',
    '-- build it\nCREATE INDEX CONCURRENTLY i ON t (a)',
    '/* note */ CREATE INDEX CONCURRENTLY i ON t (a)',
    'SELECT 1; CREATE INDEX CONCURRENTLY i ON t (a)',
  ])('%s runs outside a transaction', (sql) => {
    expect(runsOutsideTransaction(sql)).toBe(true);
  });

  test.each([
    "SELECT * FROM notes WHERE body LIKE '%concurrently%'",
    "INSERT INTO notes (body) VALUES ('CREATE INDEX CONCURRENTLY i ON t (a)')",
    'SELECT 1 -- CREATE INDEX CONCURRENTLY i ON t (a)',
    '/* CREATE INDEX CONCURRENTLY i ON t (a) */ SELECT 1',
    'SELECT concurrently FROM jobs',
    'CREATE INDEX i ON t (a)',
    "SELECT $$CREATE INDEX CONCURRENTLY i ON t (a)$$",
    "SELECT 'it''s; CREATE INDEX CONCURRENTLY i ON t (a)'",
    String.raw`SELECT E'a\'; CREATE INDEX CONCURRENTLY i ON t (a) '`,
  ])('%s runs in the usual transaction', (sql) => {
    expect(runsOutsideTransaction(sql)).toBe(false);
  });
});

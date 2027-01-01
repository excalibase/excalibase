import { describe, expect, test } from 'vitest';
import { databaseSettings, engineOptions } from './engineOptions';

const pg = { majors: [{ major: '15', available: true, documentDb: false }, { major: '16', available: true, documentDb: true }, { major: '17', available: false, documentDb: false }] };
const mysql = { defaultVersion: '8.4', versions: [{ version: '8.4' }] };

describe('engineOptions', () => {
  test('lists the published Postgres majors, DocumentDB where the major carries it, and MySQL', () => {
    expect(engineOptions(pg, mysql, true).map((o) => o.label)).toEqual(['PostgreSQL 15', 'PostgreSQL 16', 'DocumentDB on PostgreSQL 16', 'MySQL 8.4 (Alpha)']);
  });
  test('leaves MySQL out when the install does not offer it', () => {
    expect(engineOptions(pg, mysql, false).map((o) => o.label)).not.toContain('MySQL 8.4 (Alpha)');
  });
  test('an unpublished major is not offered', () => {
    expect(engineOptions(pg, undefined, false).map((o) => o.label)).not.toContain('PostgreSQL 17');
  });
  test('nothing before the catalogues load', () => {
    expect(engineOptions(undefined, undefined, true)).toEqual([]);
  });
});

describe('databaseSettings', () => {
  test('Postgres', () => expect(databaseSettings('pg:16', '')).toEqual({ databaseType: 'POSTGRESQL', postgresVersion: '16', documentDb: false }));
  test('DocumentDB', () => expect(databaseSettings('docdb:16', '')).toEqual({ databaseType: 'POSTGRESQL', postgresVersion: '16', documentDb: true }));
  test('MySQL', () => expect(databaseSettings('mysql:8.4', '')).toEqual({ databaseType: 'MYSQL', mysqlVersion: '8.4' }));
  test('a typed password is sent, a blank one is not', () => {
    expect(databaseSettings('pg:16', 'a long passphrase here')).toMatchObject({ password: 'a long passphrase here' });
    expect(databaseSettings('pg:16', '')).not.toHaveProperty('password');
  });
  test('no choice is no settings', () => expect(databaseSettings('', '')).toBeNull());
});

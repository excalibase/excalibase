import { MYSQL_STAGE, STAGE_WORDS } from '../../../../utils/stage';
import type { PostgresCatalog } from '../../../../api/postgresCatalog';
import type { MySQLCatalog } from '../../../../api/mysqlCatalog';
import type { DatabaseSettings } from '../../../../types';

export interface EngineOption {
  readonly value: string;
  readonly label: string;
}

// What the catalogues say the platform can provision; nothing is listed from memory.
export function engineOptions(pg: PostgresCatalog | undefined, mysql: MySQLCatalog | undefined, mysqlOffered: boolean): EngineOption[] {
  const majors = (pg?.majors ?? []).filter((entry) => entry.available);
  const postgres = majors.map((entry) => ({ value: `pg:${entry.major}`, label: `PostgreSQL ${entry.major}` }));
  const documentDb = majors.filter((entry) => entry.documentDb).map((entry) => ({ value: `docdb:${entry.major}`, label: `DocumentDB on PostgreSQL ${entry.major}` }));
  const mysqlVersions = mysqlOffered ? (mysql?.versions ?? []).map(({ version }) => ({ value: `mysql:${version}`, label: `MySQL ${version} (${STAGE_WORDS[MYSQL_STAGE.stage]})` })) : [];
  return [...postgres, ...documentDb, ...mysqlVersions];
}

export function databaseSettings(choice: string, password: string): DatabaseSettings | null {
  const [engine, version] = choice.split(':');
  const typed = password ? { password } : {};
  if (engine === 'pg' || engine === 'docdb') return { databaseType: 'POSTGRESQL', postgresVersion: version, documentDb: engine === 'docdb', ...typed };
  if (engine === 'mysql') return { databaseType: 'MYSQL', mysqlVersion: version, ...typed };
  return null;
}

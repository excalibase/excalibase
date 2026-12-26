import type { DatabaseInstance } from '../types';

type EngineFields = Partial<Pick<DatabaseInstance, 'documentDb' | 'noDatabase'>> & { databaseType: string };

export const DOCUMENTDB_LABEL = 'DocumentDB (MongoDB-compatible)';

// A DocumentDB project is a Postgres project created with documentDb set, so
// the flag, not databaseType, is what tells the two apart.
export function engineLabel(project: EngineFields): string {
  if (project.noDatabase === true) return 'No database';
  if (project.documentDb === true) return DOCUMENTDB_LABEL;
  if (project.databaseType === 'POSTGRESQL') return 'PostgreSQL';
  if (project.databaseType === 'MYSQL') return 'MySQL';
  return project.databaseType;
}

// A MySQL project (ADR 0041) has no Postgres pages.
export function isMySQLProject(project: { databaseType?: string } | undefined): boolean {
  return project?.databaseType === 'MYSQL';
}

// The automatic minor updates act on Postgres only: MySQL and DocumentDB
// projects have no maintenance window to show.
export function hasMaintenanceWindow(project: { databaseType?: string; documentDb?: boolean } | undefined): boolean {
  return !isMySQLProject(project) && project?.documentDb !== true;
}

// Said where a customer chooses MySQL and on a MySQL database's own panel.
export const MYSQL_BETA_NOTE =
  'MySQL is in beta. It works with backups and restore, and we are still improving it. After one very large change, you can restore to a moment before it or to a backup taken after it.';

// The backup kept after a MySQL database is deleted is a dump of that database alone. The app's users are in a database
// of their own, which it does not read (EXC-1331).
export const MYSQL_USERS_NOT_KEPT = "The kept backup does not hold your app's users and sign-in data. They are deleted for good.";

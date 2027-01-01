import type { DatabaseInstance } from '../types';

type BuildFields = { readonly status?: string; readonly databaseType?: string; readonly kind?: string };
type EngineFields = Partial<Pick<DatabaseInstance, 'documentDb' | 'noDatabase' | 'status'>> & { databaseType: string };

// A database is being built: the first one of a project, or one beside another. A project that is itself still
// being created without a database is PROVISIONING too, but names no engine. A read replica being built is not
// counted: it never gave a password, and the server refuses to reset one.
export function isDatabaseBuilding(project: BuildFields | undefined): boolean {
  return project?.status === 'PROVISIONING' && !!project.databaseType && project.kind !== 'READ_REPLICA';
}

// The project has no database yet because one is on its way (EXC-1317).
export function isAddingDatabase(project: (BuildFields & { readonly noDatabase?: boolean }) | undefined): boolean {
  return project?.noDatabase === true && isDatabaseBuilding(project);
}

export const DOCUMENTDB_LABEL = 'DocumentDB (MongoDB-compatible)';

// A DocumentDB project is a Postgres project created with documentDb set, so
// the flag, not databaseType, is what tells the two apart.
export function engineLabel(project: EngineFields): string {
  if (isAddingDatabase(project)) return 'Database being added';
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

// The backup kept after a MySQL database is deleted is a dump of that database alone. The app's users are in a database
// of their own, which it does not read (EXC-1331).
export const MYSQL_USERS_NOT_KEPT = "The kept backup does not hold your app's users and sign-in data. They are deleted for good.";

// A function's schedule is stored in the project's Postgres database (DocumentDB is one too); MySQL has none yet.
export function canSchedule(project: { databaseType?: string; noDatabase?: boolean } | undefined): boolean {
  return project?.databaseType === 'POSTGRESQL' && project.noDatabase !== true;
}

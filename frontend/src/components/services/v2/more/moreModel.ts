// The database panel's More tab: the database pages that have no tab of their own. Which one is open lives in the URL
// (?tab=more&view=roles), next to the panel's own parameters.

export type MoreView =
  | 'indexes' | 'functions' | 'triggers' | 'types' | 'extensions'
  | 'roles' | 'rls' | 'mongo-users' | 'documents'
  | 'migrations' | 'snapshots' | 'advisors';

export type MoreGroup = 'Structure' | 'Access' | 'Operations';

export interface MoreEntry {
  readonly key: MoreView;
  readonly label: string;
  readonly group: MoreGroup;
  // Works on a MySQL project too (the same pages the old routes let through).
  readonly mysql: boolean;
  readonly documentDb?: boolean;
  // Talks to the running database; a paused or still-provisioning one explains itself instead.
  readonly running: boolean;
}

export const MORE_VIEWS: readonly MoreEntry[] = [
  { key: 'indexes', label: 'Indexes', group: 'Structure', mysql: true, running: true },
  { key: 'functions', label: 'Functions', group: 'Structure', mysql: true, running: true },
  { key: 'triggers', label: 'Triggers', group: 'Structure', mysql: false, running: true },
  { key: 'types', label: 'Types', group: 'Structure', mysql: false, running: true },
  { key: 'extensions', label: 'Extensions', group: 'Structure', mysql: false, running: true },
  { key: 'roles', label: 'Roles', group: 'Access', mysql: false, running: true },
  { key: 'rls', label: 'Row-level security', group: 'Access', mysql: false, running: true },
  { key: 'mongo-users', label: 'Mongo users', group: 'Access', mysql: false, documentDb: true, running: true },
  { key: 'documents', label: 'Documents', group: 'Operations', mysql: false, documentDb: true, running: true },
  { key: 'migrations', label: 'Migrations', group: 'Operations', mysql: false, running: true },
  { key: 'snapshots', label: 'Snapshots', group: 'Operations', mysql: false, running: false },
  { key: 'advisors', label: 'Advisors', group: 'Operations', mysql: true, running: true },
];

export const DEFAULT_MORE_VIEW: MoreView = 'indexes';

export function parseMoreView(params: URLSearchParams): MoreView {
  const asked = params.get('view');
  return MORE_VIEWS.find((v) => v.key === asked)?.key ?? DEFAULT_MORE_VIEW;
}

export function moreSearch(current: URLSearchParams, view: MoreView): URLSearchParams {
  const next = new URLSearchParams(current);
  next.set('view', view);
  next.delete('table');
  return next;
}

export function moreEntries({ mysql, documentDb }: { readonly mysql: boolean; readonly documentDb: boolean }): readonly MoreEntry[] {
  return MORE_VIEWS.filter((entry) => (!mysql || entry.mysql) && (!entry.documentDb || documentDb));
}

// Rows grouped by a key, in the order the keys first appear.
export function groupBy<T>(items: readonly T[], key: (item: T) => string): [string, T[]][] {
  const groups = new Map<string, T[]>();
  for (const item of items) groups.set(key(item), [...(groups.get(key(item)) ?? []), item]);
  return [...groups];
}

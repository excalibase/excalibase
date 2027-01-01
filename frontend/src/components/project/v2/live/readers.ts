import type { ReadersChoice } from '../../../../api/liveCollections';
import type { PermissionDocument, TablePermissions } from '../../../../api/permissions';

// Who may read a collection, as the ready-made rules say it (EXC-1372). A secret
// key needs no rule. Anything else was written through the API and is left alone.
export type Readers = ReadersChoice | 'custom';

const ROLES_OF: Record<ReadersChoice, readonly string[]> = {
  nobody: [], users: ['user'], public: ['anon', 'user'],
};

export const READERS_TEXT: Record<Readers, string> = {
  nobody: 'Nobody (secret keys only)',
  users: 'Signed-in users of your app',
  public: 'Anyone with the public key',
  custom: 'Custom rules (set through the API)',
};

const readsEverything = (entry: TablePermissions) =>
  entry.select?.columns === '*' && Object.keys(entry.select.filter).length === 0 && !entry.select.limit;

export function readersOf(doc: PermissionDocument | undefined, table: string): Readers {
  const rules = (doc?.tables ?? []).filter((entry) => entry.table === table && entry.select !== undefined);
  if (rules.length === 0) return 'nobody';
  if (!rules.every(readsEverything)) return 'custom';
  const roles = rules.map((entry) => entry.role).sort((a, b) => a.localeCompare(b)).join(',');
  const match = (['users', 'public'] as const).find((readers) => ROLES_OF[readers].join(',') === roles);
  return match ?? 'custom';
}

/** The read rules of a collection as one text, to see whether somebody changed them. */
export function readRulesAsText(doc: PermissionDocument | undefined, table: string): string {
  return JSON.stringify((doc?.tables ?? []).filter((entry) => entry.table === table && entry.select !== undefined)
    .map((entry) => [entry.role, entry.select] as const).sort(([a], [b]) => a.localeCompare(b)));
}

/** The rules for writing a collection, as "role operation". */
export function writeRulesOf(doc: PermissionDocument, table: string): string[] {
  return doc.tables.filter((entry) => entry.table === table)
    .flatMap((entry) => (['insert', 'update', 'delete'] as const).filter((op) => entry[op] !== undefined).map((op) => `${entry.role} ${op}`));
}

/** The roles whose read rule is for all fields, so it covers one added later. */
export function readRolesForAllFields(doc: PermissionDocument, table: string): string[] {
  return doc.tables.filter((entry) => entry.table === table && entry.select?.columns === '*').map((entry) => entry.role);
}

/** The write rules that cover a field added later, as "role operation". A delete rule names no field. */
export function writeRulesForAllFields(doc: PermissionDocument, table: string): string[] {
  const covering = doc.tables.filter((entry) => entry.table === table)
    .flatMap((entry) => (['insert', 'update'] as const).filter((op) => entry[op]?.columns === '*').map((op) => `${entry.role} ${op}`));
  return writeRulesOf(doc, table).filter((rule) => covering.includes(rule));
}

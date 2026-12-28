import type { PermissionDocument, TablePermissions } from '../../../../api/permissions';

// Who may read a collection, as the ready-made rules say it (EXC-1372). A secret
// key needs no rule. Anything else was written through the API and is left alone.
export type Readers = 'nobody' | 'users' | 'public' | 'custom';

export const ROLES_OF: Record<Exclude<Readers, 'custom'>, readonly string[]> = {
  nobody: [], users: ['user'], public: ['anon', 'user'],
};

export const READERS_TEXT: Record<Readers, string> = {
  nobody: 'Nobody (secret keys only)',
  users: 'Signed-in users of your app',
  public: 'Anyone with the public key',
  custom: 'Custom rules (set through the API)',
};

const readsEverything = (entry: TablePermissions) =>
  entry.select !== undefined && entry.select.columns === '*' && Object.keys(entry.select.filter).length === 0 && !entry.select.limit;

export function readersOf(doc: PermissionDocument | undefined, table: string): Readers {
  const rules = (doc?.tables ?? []).filter((entry) => entry.table === table && entry.select !== undefined);
  if (rules.length === 0) return 'nobody';
  if (!rules.every(readsEverything)) return 'custom';
  const roles = rules.map((entry) => entry.role).sort().join(',');
  const match = (['users', 'public'] as const).find((readers) => ROLES_OF[readers].join(',') === roles);
  return match ?? 'custom';
}

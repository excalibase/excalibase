import type { PermissionDocument } from '../../../../api/permissions';
import { rolesWithSelect, tableKey } from '../../../../utils/permissionModel';

export interface ApiBadge {
  readonly label: string;
  readonly tone: 'ok' | 'warn' | 'bad';
  readonly title: string;
}

// Who can read a table through the API, for the table's header. Studio itself
// reads the database directly, so this is about API callers only.
export function apiBadges(doc: PermissionDocument | undefined, schema: string, table: string): readonly ApiBadge[] {
  if (!doc) return [];
  const readers = rolesWithSelect(doc, tableKey(schema, table));
  const user = readers.includes('user');
  const anon = readers.includes('anon');
  return [
    user
      ? { label: 'API: user can read', tone: 'ok', title: 'Signed-in end users can read this table through the API' }
      : { label: 'API: user no access', tone: 'warn', title: 'Signed-in end users cannot see this table through the API' },
    anon
      ? { label: 'anon: can read', tone: 'bad', title: 'Anyone with the publishable key can read this table' }
      : { label: 'anon: no access', tone: 'warn', title: 'Callers with only the publishable key cannot see this table' },
  ];
}

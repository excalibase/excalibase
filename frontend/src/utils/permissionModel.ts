import type { Operation, PermissionByOperation, PermissionDocument } from '../api/permissions';

// Reading a permission document for the Studio grid.

/** The roles every table grid shows: signed out and signed in. */
export const DEFAULT_ROLES = ['anon', 'user'] as const;

export function tableKey(schema: string, table: string): string {
  return `${schema || 'public'}.${table}`;
}

export function permissionFor<O extends Operation>(
  doc: PermissionDocument | undefined,
  table: string,
  role: string,
  operation: O,
): PermissionByOperation[O] | undefined {
  const entry = doc?.tables.find((t) => t.table === table && t.role === role);
  return entry?.[operation] as PermissionByOperation[O] | undefined;
}

function orderRoles(roles: Iterable<string>): string[] {
  const unique = [...new Set(roles)];
  const defaults = DEFAULT_ROLES.filter((role) => unique.includes(role));
  const others = unique.filter((role) => !(DEFAULT_ROLES as readonly string[]).includes(role)).sort((left, right) => left.localeCompare(right));
  return [...defaults, ...others];
}

/** The roles that can read a table. */
export function rolesWithSelect(doc: PermissionDocument | undefined, table: string): string[] {
  const roles = doc?.tables.filter((t) => t.table === table && t.select).map((t) => t.role) ?? [];
  return orderRoles(roles);
}

export function fullAccess<O extends Operation>(operation: O): PermissionByOperation[O] {
  const byOperation: PermissionByOperation = {
    select: { filter: {}, columns: '*' },
    insert: { check: {}, columns: '*' },
    update: { filter: {}, check: {}, columns: '*' },
    delete: { filter: {} },
  };
  return byOperation[operation];
}

// Who a built-in role is, for somebody who does not know its name; empty for a project's own role.
export function roleInWords(role: string): string {
  if (role === 'user') return 'every signed-in user';
  return role === 'anon' ? 'anyone, without signing in' : '';
}

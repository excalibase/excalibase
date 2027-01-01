import { type Operation, type PermissionDocument } from '../../../../api/permissions';
import { permissionFor } from '../../../../utils/permissionModel';

// The API access grid: tables down by role, one box per operation. A ticked
// box the document does not have is saved as full access; an unticked one it
// has is removed. A box the person did not touch is never sent, so a rule with
// a row filter or a column list is not replaced by full access. Tables are
// named by their qualified key (schema.table), as the permission document does.

export const LABEL: Record<Operation, string> = { select: 'Read', insert: 'Insert', update: 'Update', delete: 'Delete' };

export const operationWord = (operation: Operation) => (operation === 'select' ? 'read' : operation);

export interface AccessTable {
  readonly name: string;
  readonly schema: string;
}

export const ruleKey = (table: string, role: string, operation: Operation) => `${table}|${role}|${operation}`;

export type Draft = Readonly<Record<string, boolean>>;

export function cellOn(doc: PermissionDocument | undefined, draft: Draft, table: string, role: string, operation: Operation): boolean {
  const ticked = draft[ruleKey(table, role, operation)];
  return ticked ?? permissionFor(doc, table, role, operation) !== undefined;
}

export interface RuleChange {
  readonly table: string;
  readonly role: string;
  readonly operation: Operation;
  readonly action: 'put' | 'delete';
}

export function pendingChanges(doc: PermissionDocument | undefined, draft: Draft): RuleChange[] {
  const changes: RuleChange[] = [];
  for (const [key, ticked] of Object.entries(draft)) {
    const [name, role, operation] = key.split('|') as [string, string, Operation];
    const table = name;
    const has = permissionFor(doc, table, role, operation) !== undefined;
    if (ticked !== has) changes.push({ table, role, operation, action: ticked ? 'put' : 'delete' });
  }
  return changes;
}

// The row filter of a role's read rule, as the document has it.
export function filterSummary(doc: PermissionDocument | undefined, table: string, role: string): string {
  const filter = permissionFor(doc, table, role, 'select')?.filter;
  return filter && Object.keys(filter).length > 0 ? JSON.stringify(filter) : 'all rows';
}

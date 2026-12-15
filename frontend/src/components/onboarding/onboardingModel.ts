import type { ProjectCors } from '../../api/projectCors';
import type { PermissionDocument } from '../../api/permissions';
import type { SdkKey } from '../../api/sdkKeys';
import { tableKey } from '../../utils/permissionModel';

export type StepKey = 'project' | 'table' | 'access' | 'key' | 'origin' | 'call';

export interface TableRef {
  readonly name: string;
  readonly schema: string;
}

export interface OnboardingInput {
  readonly running: boolean;
  readonly tables?: readonly TableRef[];
  readonly permissions?: PermissionDocument;
  readonly keys?: readonly SdkKey[];
  readonly cors?: ProjectCors;
}

export interface StepState {
  readonly key: StepKey;
  readonly done: boolean;
}

export const firstTable = (tables: readonly TableRef[] | undefined): TableRef | undefined => tables?.[0];

// The roles that can already read this table through the API.
export function rolesReading(doc: PermissionDocument | undefined, table: TableRef | undefined): string[] {
  if (!doc || !table) return [];
  const key = tableKey(table.schema, table.name);
  return doc.tables.filter((entry) => entry.table === key && entry.select).map((entry) => entry.role);
}

// Each step is read from what the project already has; a read that failed or has not answered leaves its step open.
export function onboardingSteps(input: OnboardingInput): StepState[] {
  const table = firstTable(input.tables);
  const publishable = input.keys?.filter((key) => key.keyType === 'publishable') ?? [];
  const done: Record<StepKey, boolean> = {
    project: input.running,
    table: table !== undefined,
    access: rolesReading(input.permissions, table).length > 0,
    key: publishable.length > 0,
    origin: input.cors?.allowWildcard === true || (input.cors?.allowedOrigins.length ?? 0) > 0,
    call: publishable.some((key) => key.lastUsedAt !== undefined),
  };
  return (Object.keys(done) as StepKey[]).map((key) => ({ key, done: done[key] }));
}

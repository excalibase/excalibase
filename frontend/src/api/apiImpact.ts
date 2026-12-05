import { api } from './client';
import type { SqlFinding } from '../types/schema';

// The schema changes Studio can ask about before it makes them (EXC-936).
export type SchemaChange =
  | { op: 'drop_table'; table: string }
  | { op: 'rename_table'; table: string; newName: string }
  | { op: 'drop_column'; table: string; column: string }
  | { op: 'rename_column'; table: string; column: string; newName: string }
  | { op: 'set_column_type'; table: string; column: string; dataType: string }
  | { op: 'set_not_null'; table: string; column: string }
  | { op: 'drop_default'; table: string; column: string };

export interface ApiImpact {
  // True when at least one change breaks a GraphQL field or REST endpoint.
  breaking: boolean;
  // False when the schema could not be read: nothing is claimed either way.
  checked: boolean;
  advice: SqlFinding[];
}

export type ImpactStatus = 'checking' | 'breaking' | 'unchecked' | 'safe';

// Advice with these codes says part of the change was not read, so the answer is not a safe one.
const UNREAD_CODES = new Set(['api_unchecked', 'api_unavailable']);

export async function fetchApiImpact(projectId: string, changes: SchemaChange[]): Promise<ApiImpact> {
  const res = await api.post<ApiImpact>(`/schema/${projectId}/api-impact`, { changes });
  return res.data;
}

// impactOf reads an answer. Only an answer that says it was checked can be safe: a missing, partial
// or failed answer is never taken for one.
export function impactOf(impact: ApiImpact | undefined): { status: Exclude<ImpactStatus, 'checking'>; advice: SqlFinding[] } {
  const advice = impact?.advice ?? [];
  if (impact?.checked !== true) return { status: 'unchecked', advice };
  if (!impact.breaking && advice.some((finding) => UNREAD_CODES.has(finding.code))) return { status: 'unchecked', advice };
  return { status: impact.breaking ? 'breaking' : 'safe', advice };
}

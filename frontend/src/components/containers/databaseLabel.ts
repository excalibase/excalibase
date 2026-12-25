import type { SharedNames } from '../../api/projectDatabases';

// What a person reads for the database a variable refers to as ref.
export function databaseLabel(ref: string, shared?: SharedNames): string {
  const named = shared?.[ref];
  return named ? `${named.name} (${named.databaseName})` : ref;
}

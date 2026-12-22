import type { ColumnInfo } from '../types/schema';

// MySQL reports a length for its text and blob types that nobody declared.
const IMPLICIT_LENGTH = /^(tiny|medium|long)?(text|blob)$/;

// How a column's type reads. Postgres names a type without its length; MySQL's
// already carries what was declared, such as varchar(40).
export function typeLabel({ dataType, characterMaximumLength }: Pick<ColumnInfo, 'dataType' | 'characterMaximumLength'>): string {
  if (!characterMaximumLength || dataType.includes('(') || IMPLICIT_LENGTH.test(dataType)) return dataType;
  return `${dataType}(${characterMaximumLength})`;
}

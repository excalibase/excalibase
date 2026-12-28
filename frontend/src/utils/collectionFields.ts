import type { MongoDocument } from '../api/documents';

// What a DocumentDB project declares of a collection (EXC-1372), proposed from
// a sample. The person confirms it; nothing is declared from the sample alone.

export const FIELD_TYPES = ['string', 'int', 'long', 'double', 'boolean', 'datetime', 'objectId'] as const;
export type FieldType = (typeof FIELD_TYPES)[number];
export type IdType = 'objectId' | 'string' | 'int' | 'long';

export const MAX_FIELDS = 200;
export const NAME_RULE = 'Use letters, digits and underscores, starting with a letter (63 at most).';

export interface ProposedField {
  readonly name: string;
  readonly type: FieldType;
  readonly shown: boolean;
  readonly sensitive: boolean;
}

export interface Proposal {
  readonly idType: IdType;
  readonly fields: ProposedField[];
  readonly skipped: { readonly name: string; readonly why: string }[];
}

export const canBeDeclared = (name: string) => /^[A-Za-z][A-Za-z0-9_]{0,62}$/.test(name);

const SENSITIVE = /pass|secret|token|api_?key|private|hash|salt|ssn|credit|card|cvv|otp|^pin$/i;

const EXTENDED: Record<string, FieldType> = {
  $oid: 'objectId', $numberInt: 'int', $numberLong: 'long', $numberDouble: 'double', $date: 'datetime',
};

// The type of one value of canonical extended JSON; null for what cannot be declared.
function typeOf(value: unknown): FieldType | null {
  if (typeof value === 'string') return 'string';
  if (typeof value === 'boolean') return 'boolean';
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null;
  const keys = Object.keys(value);
  return (keys.length === 1 && EXTENDED[keys[0]]) || null;
}

function idTypeOf(documents: readonly MongoDocument[]): IdType {
  const type = typeOf(documents[0]?._id);
  return type === 'string' || type === 'int' || type === 'long' ? type : 'objectId';
}

function typesByName(documents: readonly MongoDocument[]): Map<string, Set<FieldType | null>> {
  const types = new Map<string, Set<FieldType | null>>();
  for (const document of documents) {
    for (const [name, value] of Object.entries(document)) {
      if (name === '_id') continue;
      const seen = types.get(name) ?? new Set<FieldType | null>();
      types.set(name, seen.add(typeOf(value)));
    }
  }
  return types;
}

function whyNot(name: string, types: Set<FieldType | null>): string | null {
  if (name === 'id') return 'the name id is taken by the document id';
  if (!canBeDeclared(name)) return 'the name has characters that cannot be declared';
  if (types.has(null)) return 'nested objects, lists and empty values are not served';
  return types.size > 1 ? 'the sample holds more than one type' : null;
}

export function proposeFields(documents: readonly MongoDocument[]): Proposal {
  const fields: ProposedField[] = [];
  const skipped: { name: string; why: string }[] = [];
  let shown = 0;
  for (const [name, types] of typesByName(documents)) {
    const why = whyNot(name, types);
    if (why) {
      skipped.push({ name, why });
      continue;
    }
    const sensitive = SENSITIVE.test(name);
    const tick = !sensitive && shown < MAX_FIELDS;
    if (tick) shown += 1;
    fields.push({ name, type: [...types][0] as FieldType, shown: tick, sensitive });
  }
  return { idType: idTypeOf(documents), fields, skipped };
}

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

// Long words count anywhere in a name, short ones only as a word of it.
const SECRET_ANYWHERE = /passw|passphrase|secret|token|api_?key|private/i;
const SECRET_WORD = /^(pass|pwd|hash|hashed|salt|ssn|credit|cards?|cvv|cvc|otp|pin|iban)$/i;
const wordsOf = (name: string) => name.replace(/([a-z0-9])([A-Z])/g, '$1 $2').split(/[ _]+/);
const looksSecret = (name: string) => SECRET_ANYWHERE.test(name) || wordsOf(name).some((word) => SECRET_WORD.test(word));

const EXTENDED: Record<string, FieldType> = {
  $oid: 'objectId', $numberInt: 'int', $numberLong: 'long', $numberDouble: 'double', $numberDecimal: 'double', $date: 'datetime',
};

type Seen = FieldType | 'empty' | 'nested' | 'other';

// The type of one value of canonical extended JSON, or why it has none.
function typeOf(value: unknown): Seen {
  if (value === null || value === undefined) return 'empty';
  if (typeof value === 'string') return 'string';
  if (typeof value === 'boolean') return 'boolean';
  if (typeof value !== 'object') return 'other';
  if (Array.isArray(value)) return 'nested';
  const keys = Object.keys(value);
  if (keys.length === 1 && EXTENDED[keys[0]]) return EXTENDED[keys[0]];
  return keys.some((key) => key.startsWith('$')) ? 'other' : 'nested';
}

function idTypeOf(documents: readonly MongoDocument[]): IdType {
  const type = typeOf(documents[0]?._id);
  return type === 'string' || type === 'int' || type === 'long' ? type : 'objectId';
}

function typesByName(documents: readonly MongoDocument[]): Map<string, Set<Seen>> {
  const types = new Map<string, Set<Seen>>();
  for (const document of documents) {
    for (const [name, value] of Object.entries(document)) {
      if (name === '_id') continue;
      const seen = types.get(name) ?? new Set<Seen>();
      types.set(name, seen.add(typeOf(value)));
    }
  }
  return types;
}

// held is what the sample holds, documents without a value left aside.
function whyNot(name: string, held: readonly Seen[]): string | null {
  if (name === 'id') return 'the name id is taken by the document id';
  if (!canBeDeclared(name)) return 'the name has characters that cannot be declared';
  if (held.includes('nested')) return 'nested objects and lists are not served';
  if (held.includes('other')) return 'this kind of value is not served';
  if (held.length === 0) return 'empty in every sampled document; add it by name if you know its type';
  return held.length > 1 ? 'the sample holds more than one type' : null;
}

export function proposeFields(documents: readonly MongoDocument[]): Proposal {
  const fields: ProposedField[] = [];
  const skipped: { name: string; why: string }[] = [];
  let shown = 0;
  for (const [name, types] of typesByName(documents)) {
    const held = [...types].filter((type) => type !== 'empty');
    const why = whyNot(name, held);
    if (why) {
      skipped.push({ name, why });
      continue;
    }
    const sensitive = looksSecret(name);
    const tick = !sensitive && shown < MAX_FIELDS;
    if (tick) shown += 1;
    fields.push({ name, type: held[0] as FieldType, shown: tick, sensitive });
  }
  return { idType: idTypeOf(documents), fields, skipped };
}

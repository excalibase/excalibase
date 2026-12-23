// The part of a row policy's SQL the builder can show: comparisons of one column with a value, joined by AND or OR.
// Anything else stays text. The server and Postgres stay the judges of what an expression may say.

export type ValueKind = 'text' | 'number' | 'boolean' | 'user' | 'setting';

export interface Value {
  readonly kind: ValueKind;
  readonly text: string;
}

const IS_NULL = 'IS NULL';
const IS_NOT_NULL = 'IS NOT NULL';
export const OPERATORS = ['=', '<>', '>', '>=', '<', '<=', 'LIKE', 'IN', IS_NULL, IS_NOT_NULL] as const;
export type Operator = (typeof OPERATORS)[number];
export type Join = 'AND' | 'OR';

export interface Condition {
  readonly type: 'condition';
  readonly column: string;
  readonly op: Operator;
  readonly values: readonly Value[];
}

export interface Group {
  readonly type: 'group';
  readonly join: Join;
  readonly items: readonly Node[];
}

export type Node = Condition | Group;

export const EMPTY_GROUP: Group = { type: 'group', join: 'AND', items: [] };
export const TAKES_NONE: readonly Operator[] = [IS_NULL, IS_NOT_NULL];
export const NUMBER = /^-?\d+(\.\d+)?$/;

const quoted = (text: string, mark: string) => mark + text.split(mark).join(mark + mark) + mark;

function writeValue({ kind, text }: Value): string {
  if (kind === 'user') return 'current_user';
  if (kind === 'setting') return `current_setting(${quoted(text, "'")}, true)`;
  return kind === 'text' ? quoted(text, "'") : text;
}

function writeCondition({ column, op, values }: Condition): string {
  const name = quoted(column, '"');
  if (op === IS_NULL || op === IS_NOT_NULL) return `${name} ${op}`;
  if (op === 'IN') return `${name} IN (${values.map(writeValue).join(', ')})`;
  return `${name} ${op} ${values.map(writeValue).join('')}`;
}

const writeNode = (node: Node): string => (node.type === 'condition' ? writeCondition(node) : `(${formatSql(node)})`);

export const formatSql = (group: Group): string => group.items.map(writeNode).join(` ${group.join} `);

interface Token {
  readonly type: 'string' | 'name' | 'number' | 'word' | 'symbol';
  readonly text: string;
}

const PATTERNS: ReadonlyArray<readonly [Token['type'], RegExp]> = [
  ['string', /'(?:[^']|'')*'/y],
  ['name', /"(?:[^"]|"")+"/y],
  ['number', /-?\d+(?:\.\d+)?/y],
  ['word', /[A-Za-z_][A-Za-z0-9_$]*/y],
  ['symbol', /<>|!=|>=|<=|[=<>(),]/y],
];

const unquoted = (text: string) => text.slice(1, -1).split(text[0] + text[0]).join(text[0]);

function tokenAt(sql: string, position: number): { token: Token; end: number } | null {
  for (const [type, pattern] of PATTERNS) {
    pattern.lastIndex = position;
    const found = pattern.exec(sql)?.[0];
    if (found === undefined) continue;
    const text = type === 'string' || type === 'name' ? unquoted(found) : found;
    return { token: { type, text }, end: position + found.length };
  }
  return null;
}

function tokensOf(sql: string): Token[] | null {
  const tokens: Token[] = [];
  let position = 0;
  while (position < sql.length) {
    if (/\s/.test(sql[position])) {
      position += 1;
      continue;
    }
    const next = tokenAt(sql, position);
    if (!next) return null;
    tokens.push(next.token);
    position = next.end;
  }
  return tokens;
}

// Every word Postgres reserves (plus exists and system_user). Unquoted, none of them is a column: several are
// values (session_user, current_date), and quoting one would change what the policy compares.
const KEYWORDS = new Set(('all analyse analyze and any array as asc asymmetric authorization between binary both case cast check '
  + 'collate collation column concurrently constraint create cross current_catalog current_date current_role current_schema '
  + 'current_setting current_time current_timestamp current_user default deferrable desc distinct do else end except exists '
  + 'false fetch for foreign freeze from full grant group having ilike in initially inner intersect into is isnull join '
  + 'lateral leading left like limit localtime localtimestamp natural not notnull null offset on only or order outer '
  + 'overlaps placing primary references returning right select session_user similar some symmetric system_user table '
  + 'tablesample then to trailing true union unique user using variadic verbose when where window with').split(' '));

class Unreadable extends Error {}

class Reader {
  private position = 0;

  private readonly tokens: readonly Token[];

  constructor(tokens: readonly Token[]) {
    this.tokens = tokens;
  }

  done = () => this.position >= this.tokens.length;

  private take(): Token {
    const token = this.tokens[this.position];
    if (!token) throw new Unreadable();
    this.position += 1;
    return token;
  }

  // Takes the next token when it is this symbol or keyword, and says whether it did.
  private accept(text: string): boolean {
    const token = this.tokens[this.position];
    const matches = !!token && (token.type === 'symbol' || token.type === 'word') && token.text.toLowerCase() === text;
    if (matches) this.position += 1;
    return matches;
  }

  private expect(text: string) {
    if (!this.accept(text)) throw new Unreadable();
  }

  group(): Group {
    const items = [this.term()];
    let join: Join | null = null;
    for (;;) {
      let next: Join | null = null;
      if (this.accept('and')) next = 'AND';
      else if (this.accept('or')) next = 'OR';
      if (!next) return { type: 'group', join: join ?? 'AND', items };
      // AND binds tighter than OR; a mix without brackets is left as text rather than regrouped.
      if (join && next !== join) throw new Unreadable();
      join = next;
      items.push(this.term());
    }
  }

  private term(): Node {
    if (!this.accept('(')) return this.condition();
    const inner = this.group();
    this.expect(')');
    return inner;
  }

  private column(): string {
    const token = this.take();
    if (token.type === 'name') return token.text;
    const bare = token.type === 'word' && !KEYWORDS.has(token.text.toLowerCase());
    if (!bare) throw new Unreadable();
    return token.text.toLowerCase();
  }

  private condition(): Condition {
    const column = this.column();
    const made = (op: Operator, values: Value[]): Condition => ({ type: 'condition', column, op, values });
    if (this.accept('is')) {
      const op = this.accept('not') ? IS_NOT_NULL : IS_NULL;
      this.expect('null');
      return made(op, []);
    }
    if (this.accept('in')) return made('IN', this.list());
    if (this.accept('like')) return made('LIKE', [this.value()]);
    const symbol = this.take();
    const op = symbol.text === '!=' ? '<>' : symbol.text;
    if (symbol.type !== 'symbol' || !(OPERATORS as readonly string[]).includes(op)) throw new Unreadable();
    return made(op as Operator, [this.value()]);
  }

  private list(): Value[] {
    this.expect('(');
    const values = [this.value()];
    while (this.accept(',')) values.push(this.value());
    this.expect(')');
    return values;
  }

  private value(): Value {
    const token = this.take();
    if (token.type === 'string') return { kind: 'text', text: token.text };
    if (token.type === 'number') return { kind: 'number', text: token.text };
    const word = token.type === 'word' ? token.text.toLowerCase() : '';
    if (word === 'true' || word === 'false') return { kind: 'boolean', text: word };
    if (word === 'current_user') return { kind: 'user', text: '' };
    if (word !== 'current_setting') throw new Unreadable();
    return this.setting();
  }

  private setting(): Value {
    this.expect('(');
    const name = this.take();
    if (name.type !== 'string') throw new Unreadable();
    this.expect(',');
    this.expect('true');
    this.expect(')');
    return { kind: 'setting', text: name.text };
  }
}

// null: text the builder cannot show.
export function parseSql(sql: string): Group | null {
  const tokens = tokensOf(sql);
  if (!tokens) return null;
  if (tokens.length === 0) return EMPTY_GROUP;
  const reader = new Reader(tokens);
  try {
    const group = reader.group();
    return reader.done() ? group : null;
  } catch (err) {
    if (err instanceof Unreadable) return null;
    throw err;
  }
}

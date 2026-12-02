// Comments, strings, quoted names and dollar-quoted bodies hold text a keyword must not match in.
const QUOTED_OR_COMMENT = new RegExp(
  [
    String.raw`--[^\n]*`,
    String.raw`/\*[\s\S]*?\*/`,
    String.raw`(?<![\w$])[eE]'(?:[^'\\]|\\[\s\S]|'')*'`,
    String.raw`'(?:[^']|'')*'`,
    String.raw`"(?:[^"]|"")*"`,
    String.raw`(?<![\w$])\$([A-Za-z_]\w*)?\$[\s\S]*?\$\1\$`,
  ].join('|'),
  'g',
);

// Postgres refuses these inside a transaction block.
const OWN_RUN = [
  /^create\s+(?:unique\s+)?index\s+concurrently\b/i,
  /^drop\s+index\s+concurrently\b/i,
  /^reindex\b[\s\S]*\bconcurrently\b/i,
  /^refresh\s+materialized\s+view\s+concurrently\b/i,
  /^alter\s+table\b[\s\S]*\bdetach\s+partition\b[\s\S]*\bconcurrently\b/i,
];

// runsOutsideTransaction says a statement of sql cannot run inside the
// transaction the SQL route wraps a run in.
export function runsOutsideTransaction(sql: string): boolean {
  return sql
    .replace(QUOTED_OR_COMMENT, ' ')
    .split(';')
    .map((statement) => statement.trim())
    .some((statement) => OWN_RUN.some((pattern) => pattern.test(statement)));
}

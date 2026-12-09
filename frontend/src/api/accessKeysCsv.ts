// A spreadsheet runs a cell that starts with one of these as a formula.
const FORMULA_START = /^\s*[=+\-@]|^[\t\r\n]/;

const HEADER = ['Access key ID', 'Secret access key', 'Name', 'Expires', 'Bearer token'];

function quoted(value: string): string {
  return `"${value.replaceAll('"', '""')}"`;
}

// For text a person typed: a leading apostrophe makes the cell text, not a formula.
export function csvCell(value: string): string {
  return quoted(FORMULA_START.test(value) ? `'${value}` : value);
}

export interface NewKeyRow {
  readonly keyId: string;
  readonly secret: string;
  readonly bearer: string;
  readonly name: string;
  readonly expiresAt?: string | null;
}

// The key ID and the secret are issued by the server and never typed, so they
// are written as they are: a guard would change the secret. A spreadsheet may
// still misread a secret that starts with '-', so the bearer token is there too.
export function newKeyCsv(row: NewKeyRow): string {
  const line = [quoted(row.keyId), quoted(row.secret), csvCell(row.name), csvCell(row.expiresAt ?? 'Never'), quoted(row.bearer)];
  return `${HEADER.map(quoted).join(',')}\r\n${line.join(',')}\r\n`;
}

// Hands the file to the browser through a short-lived object, never a link
// that carries the text.
export function downloadCsv(filename: string, csv: string): void {
  const url = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  link.click();
  URL.revokeObjectURL(url);
}

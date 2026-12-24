import { describe, it, expect, vi, beforeEach } from 'vitest';
import { api } from './client';
import {
  buildImportForm,
  buildPreviewForm,
  importTable,
  previewImport,
  grantSelect,
  importErrorOf,
  toImportOptions,
  fetchImportLimits,
  fileLimitProblem,
  describeLimits,
  type ImportLimits,
  type ImportPreview,
} from './tableImport';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const options = {
  schema: 'public',
  table: 'people',
  mode: 'create' as const,
  hasHeader: true,
  columns: [{ source: 0, name: 'name', type: 'text' as const }],
};

describe('tableImport api', () => {
  beforeEach(() => vi.clearAllMocks());

  it('sends the options before the file, as the server requires', () => {
    const file = new File(['a\n1\n'], 'a.csv');
    const keys = [...buildImportForm(options, file).keys()];
    expect(keys).toEqual(['options', 'file']);
  });

  it('sends preview settings before the file', () => {
    const file = new File(['a\n1\n'], 'a.csv');
    const form = buildPreviewForm(file, { hasHeader: false, delimiter: ';', sheet: 'Data' });
    expect([...form.keys()]).toEqual(['hasHeader', 'delimiter', 'sheet', 'file']);
    expect(form.get('hasHeader')).toBe('false');
  });

  it('posts a Google Sheets link as JSON and never a file', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { columns: [], rows: [] } });
    await previewImport(
      'p1',
      { kind: 'sheets', url: 'https://docs.google.com/spreadsheets/d/x' },
      { hasHeader: true },
    );
    expect(api.post).toHaveBeenCalledWith(
      '/schema/p1/import/preview',
      { sheetsUrl: 'https://docs.google.com/spreadsheets/d/x', hasHeader: true },
      expect.any(Object),
    );
  });

  it('gives a long import its own timeout and reports upload progress', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { rows: 3 } });
    const progress = vi.fn();
    const file = new File(['a\n1\n'], 'a.csv');
    await importTable('p1', { kind: 'file', file }, options, progress);
    const config = vi.mocked(api.post).mock.calls[0][2] as {
      timeout: number;
      onUploadProgress: (e: { loaded: number; total?: number }) => void;
    };
    expect(config.timeout).toBeGreaterThanOrEqual(15 * 60 * 1000);
    config.onUploadProgress({ loaded: 50, total: 100 });
    expect(progress).toHaveBeenCalledWith(50);
  });

  it('grants a read-all select permission for a role', async () => {
    vi.mocked(api.put).mockResolvedValue({ data: {} });
    await grantSelect('p1', 'public', 'people', 'anon');
    expect(api.put).toHaveBeenCalledWith(
      '/provision/p1/permissions/tables/public.people/roles/anon/select',
      { filter: {}, columns: '*' },
    );
  });

  it('reads row errors out of a refusal', () => {
    const err = {
      response: {
        status: 422,
        data: { error: 'bad rows', rowErrors: [{ line: 3, message: 'x' }] },
      },
    };
    expect(importErrorOf(err)).toEqual({
      message: 'bad rows',
      rowErrors: [{ line: 3, message: 'x' }],
    });
    expect(importErrorOf(new Error('network'))).toEqual({ message: 'network', rowErrors: [] });
  });

  // An edge in front of the server refuses a large body with its own page, not the API's JSON.
  it('words a 413 that did not come from the server', () => {
    const err = Object.assign(new Error('Request failed with status code 413'), {
      response: { status: 413, data: '<html><body><h1>413 Payload Too Large</h1></body></html>' },
    });
    expect(importErrorOf(err)).toEqual({
      message: 'The file is too large to upload. Split it into smaller files and import them one at a time.',
      rowErrors: [],
    });
  });

  it('turns an edited preview into options, leaving skipped columns out', () => {
    const preview: ImportPreview = {
      format: 'csv',
      hasHeader: true,
      rows: [],
      sampledRows: 0,
      columns: [
        { source: 0, sourceName: 'Name', name: 'name', type: 'text' },
        { source: 1, sourceName: 'Age', name: 'age', type: 'integer' },
      ],
      limits: { maxBytes: 1, maxXlsxBytes: 1, maxRows: 1, maxColumns: 1 },
    };
    const built = toImportOptions(preview, {
      schema: 'public',
      table: 'people',
      mode: 'create',
      primaryKey: '',
      columns: [
        { include: true, name: 'full_name', type: 'text' },
        { include: false, name: 'age', type: 'integer' },
      ],
    });
    expect(built.columns).toEqual([{ source: 0, name: 'full_name', type: 'text' }]);
    expect(built.hasHeader).toBe(true);
    expect(built.primaryKey).toBeUndefined();
  });

  it('imports a Google Sheet as JSON with its options', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { rows: 1 } });
    await importTable(
      'p1',
      { kind: 'sheets', url: 'https://docs.google.com/spreadsheets/d/x' },
      options,
    );
    expect(api.post).toHaveBeenCalledWith(
      '/schema/p1/import',
      { sheetsUrl: 'https://docs.google.com/spreadsheets/d/x', options },
      expect.any(Object),
    );
    const config = vi.mocked(api.post).mock.calls[0][2] as {
      onUploadProgress: (e: { loaded: number; total?: number }) => void;
    };
    expect(() => config.onUploadProgress({ loaded: 1 })).not.toThrow();
  });

  it('a preview sends a file with its read settings', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { columns: [], rows: [] } });
    const file = new File(['a\n'], 'a.csv');
    await previewImport('p1', { kind: 'file', file }, { hasHeader: true });
    const form = vi.mocked(api.post).mock.calls[0][1] as FormData;
    expect([...form.keys()]).toEqual(['hasHeader', 'file']);
  });

  it('a file goes as multipart, not as the instance default JSON', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { columns: [], rows: [] } });
    const file = new File(['a\n'], 'a.csv');
    await previewImport('p1', { kind: 'file', file }, { hasHeader: true });
    expect(vi.mocked(api.post).mock.calls[0][2]).toMatchObject({ headers: { 'Content-Type': 'multipart/form-data' } });
  });

  it('an unknown failure still has a message', () => {
    expect(importErrorOf('weird')).toEqual({ message: 'The import failed', rowErrors: [] });
    expect(importErrorOf({ response: { data: { error: 'no rows' } } })).toEqual({
      message: 'no rows',
      rowErrors: [],
    });
  });

  it('a chosen primary key is kept for a create and dropped for an append', () => {
    const preview: ImportPreview = {
      format: 'csv',
      hasHeader: false,
      rows: [],
      sampledRows: 0,
      columns: [{ source: 0, sourceName: '', name: 'column_1', type: 'text' }],
      limits: { maxBytes: 1, maxXlsxBytes: 1, maxRows: 1, maxColumns: 1 },
    };
    const target = {
      schema: 'public',
      table: 't',
      mode: 'create' as const,
      primaryKey: 'code',
      columns: [{ include: true, name: 'code', type: 'text' as const }],
    };
    expect(toImportOptions(preview, target).primaryKey).toBe('code');
    expect(toImportOptions(preview, { ...target, mode: 'append' }).primaryKey).toBeUndefined();
    expect(toImportOptions(preview, { ...target, columns: [] }).columns).toEqual([]);
  });
});

const MIB = 1 << 20;
const limits: ImportLimits = { maxBytes: 50 * MIB, maxXlsxBytes: 20 * MIB, maxRows: 1_000_000, maxColumns: 500 };

function fileOfSize(name: string, size: number): File {
  const file = new File(['x'], name);
  Object.defineProperty(file, 'size', { value: size });
  return file;
}

describe('import limits', () => {
  beforeEach(() => vi.clearAllMocks());

  it('reads the plan allowance from the server', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: limits });
    expect(await fetchImportLimits('p1')).toEqual(limits);
    expect(api.get).toHaveBeenCalledWith('/schema/p1/import/limits');
  });

  it('refuses a text file over the byte limit before any upload', () => {
    const message = fileLimitProblem(fileOfSize('big.csv', 51 * MIB), limits);
    expect(message).toContain('big.csv');
    expect(message).toContain('50.0 MB');
    // The number is the upload's, which a bigger plan does not raise.
    expect(message).not.toContain('Your plan');
  });

  it('holds a workbook to the smaller workbook limit', () => {
    expect(fileLimitProblem(fileOfSize('book.xlsx', 25 * MIB), limits)).toContain('20.0 MB');
    expect(fileLimitProblem(fileOfSize('book.XLSX', 25 * MIB), limits)).toContain('20.0 MB');
    expect(fileLimitProblem(fileOfSize('book.csv', 25 * MIB), limits)).toBeNull();
  });

  it('accepts a file at the limit, and any file when the limits are unknown', () => {
    expect(fileLimitProblem(fileOfSize('edge.csv', 50 * MIB), limits)).toBeNull();
    expect(fileLimitProblem(fileOfSize('huge.csv', 900 * MIB), undefined)).toBeNull();
  });

  it('states the size, row and column limits up front', () => {
    const text = describeLimits(limits);
    expect(text).toContain('50.0 MB');
    expect(text).toContain('1,000,000 rows');
    expect(text).toContain('500 columns');
    expect(text).toContain('20.0 MB');
  });
});

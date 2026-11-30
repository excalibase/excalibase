import { API_BASE } from '../api/base';

export interface SnapshotExportOptions {
  format?: 'custom' | 'plain';
  schemaOnly?: boolean;
  dataOnly?: boolean;
  tables?: string[];
  excludeTables?: string[];
}

// A snapshot is streamed from the server as it is dumped and kept nowhere, so
// there is no list to load: the export is a plain link the browser downloads.
export function snapshotExportUrl(projectId: string, options: SnapshotExportOptions = {}): string {
  const query = new URLSearchParams();
  if (options.format) query.set('format', options.format);
  if (options.schemaOnly) query.set('schemaOnly', 'true');
  if (options.dataOnly) query.set('dataOnly', 'true');
  options.tables?.forEach((table) => query.append('tables', table));
  options.excludeTables?.forEach((table) => query.append('excludeTables', table));
  const base = `${API_BASE}/provision/${projectId}/snapshot/export`;
  const suffix = query.toString();
  return suffix ? `${base}?${suffix}` : base;
}

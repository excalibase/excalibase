import { API_BASE } from '../api/base';

export interface SnapshotExportOptions {
  format?: 'custom' | 'plain';
  schemaOnly?: boolean;
  dataOnly?: boolean;
  tables?: string[];
  excludeTables?: string[];
}

// A snapshot is streamed from the server as it is dumped and kept nowhere, so
// there is no list to load: the page submits a form and the browser downloads
// the response. A form post always sends Origin, which the server checks for a
// cookie session; a plain link may arrive without a Referer.
export function snapshotExportAction(projectId: string): string {
  return `${API_BASE}/provision/${projectId}/snapshot/export`;
}

export function snapshotExportFields(options: SnapshotExportOptions = {}): Array<[string, string]> {
  const fields: Array<[string, string]> = [];
  if (options.format) fields.push(['format', options.format]);
  if (options.schemaOnly) fields.push(['schemaOnly', 'true']);
  if (options.dataOnly) fields.push(['dataOnly', 'true']);
  options.tables?.forEach((table) => fields.push(['tables', table]));
  options.excludeTables?.forEach((table) => fields.push(['excludeTables', table]));
  return fields;
}

import type { StorageObject } from '../../../../hooks/useStorage';

export interface FolderRow {
  readonly name: string;
  readonly prefix: string;
}

export interface FileRow {
  readonly key: string;
  readonly name: string;
  readonly size: number;
  readonly modified: string;
  readonly mimeType?: string;
}

export interface Crumb {
  readonly label: string;
  readonly prefix: string;
}

// A bucket holds flat keys; a "/" in one makes a folder. This groups the keys one level below `prefix`.
export function listAt(objects: readonly StorageObject[], prefix: string, filter: string): { folders: FolderRow[]; files: FileRow[] } {
  const needle = filter.trim().toLowerCase();
  const folders = new Map<string, FolderRow>();
  const files: FileRow[] = [];
  for (const object of objects) {
    if (!object.key.startsWith(prefix)) continue;
    const rest = object.key.slice(prefix.length);
    const slash = rest.indexOf('/');
    const name = slash === -1 ? rest : rest.slice(0, slash + 1);
    if (name === '' || !name.toLowerCase().includes(needle)) continue;
    if (slash === -1) files.push({ key: object.key, name, size: object.size, modified: object.updatedAt, mimeType: object.mimeType });
    else folders.set(name, { name, prefix: `${prefix}${name}` });
  }
  const byName = (a: { name: string }, b: { name: string }) => a.name.localeCompare(b.name);
  return { folders: [...folders.values()].sort(byName), files: files.sort(byName) };
}

export function crumbs(bucket: string, prefix: string): Crumb[] {
  const parts = prefix.split('/').filter(Boolean);
  return [{ label: bucket, prefix: '' }, ...parts.map((label, i) => ({ label, prefix: `${parts.slice(0, i + 1).join('/')}/` }))];
}

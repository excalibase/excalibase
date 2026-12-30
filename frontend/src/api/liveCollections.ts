import { api } from './client';
import type { FieldType, IdType } from '../utils/collectionFields';

// A DocumentDB project's live collections (EXC-1372).

export interface DeclaredCollection {
  name: string;
  id?: IdType;
  fields?: Record<string, FieldType>;
}

export interface LiveCheck {
  database: string;
  sqlTables: string[];
  /** tables an edge function made. */
  edgeTables: string[];
  sqlFunctions: string[];
  realtimeSetUp: boolean;
  /** the server's words on what to do about what stands in the way; empty when nothing does. */
  advice: string;
}

const base = (projectId: string) => `/provision/${encodeURIComponent(projectId)}/documentdb`;

export async function getDeclaredCollections(projectId: string): Promise<DeclaredCollection[]> {
  return (await api.get<{ collections: DeclaredCollection[] }>(`${base(projectId)}/collections/`)).data.collections;
}

export async function getLiveCheck(projectId: string): Promise<LiveCheck> {
  return (await api.get<LiveCheck>(`${base(projectId)}/live-check`)).data;
}

export async function switchCollectionOn(projectId: string, { name, ...body }: DeclaredCollection): Promise<void> {
  await api.put(`${base(projectId)}/collections/${encodeURIComponent(name)}`, body);
}

export async function switchCollectionOff(projectId: string, name: string): Promise<void> {
  await api.delete(`${base(projectId)}/collections/${encodeURIComponent(name)}`);
}

export interface FieldChange {
  add: Record<string, FieldType>;
  remove: string[];
}

// Only what changes is sent; the server applies it to what is stored now.
export async function changeCollectionFields(projectId: string, name: string, change: FieldChange): Promise<void> {
  await api.patch(`${base(projectId)}/collections/${encodeURIComponent(name)}`, change);
}

export type ReadersChoice = 'nobody' | 'users' | 'public';

// The server works out the rules from what is stored now.
export async function setCollectionReaders(projectId: string, name: string, readers: ReadersChoice): Promise<void> {
  await api.put(`${base(projectId)}/collections/${encodeURIComponent(name)}/readers/`, { readers });
}

export async function setUpDocumentRealtime(projectId: string, confirmRestart: boolean): Promise<void> {
  await api.post(`${base(projectId)}/realtime`, { confirmRestart });
}

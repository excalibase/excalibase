import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  getDeclaredCollections, getLiveCheck, setUpDocumentRealtime, switchCollectionOff, switchCollectionOn,
  setCollectionReaders, changeCollectionFields, type DeclaredCollection, type FieldChange, type ReadersChoice,
} from '../api/liveCollections';
import { useProjectIsDocumentDB } from './useDocuments';
import { useProjectRead } from './useProjectGate';

const liveKey = (projectId: string) => ['live-collections', projectId] as const;

/** reread asks the server again even when the list was read a moment ago. */
export function useDeclaredCollections(projectId: string, enabled: boolean, reread = false) {
  return useQuery({
    queryKey: [...liveKey(projectId), 'declared'], queryFn: () => getDeclaredCollections(projectId), enabled,
    ...(reread ? { refetchOnMount: 'always' as const } : {}),
  });
}

export function useLiveCheck(projectId: string, enabled: boolean) {
  return useQuery({ queryKey: [...liveKey(projectId), 'check'], queryFn: () => getLiveCheck(projectId), enabled, retry: false });
}

export interface SwitchOnVars {
  readonly collection: DeclaredCollection;
  /** realtime is set up first on a project made before it existed. */
  readonly setUp: boolean;
  readonly confirmRestart: boolean;
}

export function useSwitchOn(projectId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ collection, setUp, confirmRestart }: SwitchOnVars) => {
      if (setUp) await setUpDocumentRealtime(projectId, confirmRestart);
      await switchCollectionOn(projectId, collection);
    },
    onSettled: () => Promise.all([
      qc.invalidateQueries({ queryKey: liveKey(projectId) }),
      qc.invalidateQueries({ queryKey: ['permissions', projectId] }),
    ]),
  });
}

export function useSwitchOff(projectId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => switchCollectionOff(projectId, name),
    onSettled: () => Promise.all([
      qc.invalidateQueries({ queryKey: liveKey(projectId) }),
      qc.invalidateQueries({ queryKey: ['permissions', projectId] }),
    ]),
  });
}

export function useChangeFields(projectId: string, name: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (change: FieldChange) => changeCollectionFields(projectId, name, change),
    onSettled: () => qc.invalidateQueries({ queryKey: liveKey(projectId) }),
  });
}

export function useSetReaders(projectId: string, name: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (readers: ReadersChoice) => setCollectionReaders(projectId, name, readers),
    // What the page shows is what the server holds, whether or not it agreed.
    onSettled: () => qc.invalidateQueries({ queryKey: ['permissions', projectId] }),
  });
}

/** documents: the project has a collections panel. sqlReplaced: a collection is live, so SQL tables are not served. */
export function useLiveProject(projectId: string) {
  const documents = useProjectIsDocumentDB(projectId).data === true;
  const { ask } = useProjectRead(projectId, 'viewer');
  const declared = useDeclaredCollections(projectId, documents && ask);
  return { documents, sqlReplaced: documents && (declared.data?.length ?? 0) > 0 };
}

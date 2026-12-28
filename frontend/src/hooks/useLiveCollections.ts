import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  getDeclaredCollections, getLiveCheck, setUpDocumentRealtime, switchCollectionOff, switchCollectionOn,
  type DeclaredCollection,
} from '../api/liveCollections';
import { useProjectIsDocumentDB } from './useDocuments';
import { useProjectGate } from './useProjectGate';

const liveKey = (projectId: string) => ['live-collections', projectId] as const;

export function useDeclaredCollections(projectId: string, enabled: boolean) {
  return useQuery({ queryKey: [...liveKey(projectId), 'declared'], queryFn: () => getDeclaredCollections(projectId), enabled });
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

/** documents: the project has a collections panel. sqlReplaced: a collection is live, so SQL tables are not served. */
export function useLiveProject(projectId: string) {
  const documents = useProjectIsDocumentDB(projectId).data === true;
  const { allowed } = useProjectGate(projectId, 'admin', 'switching live collections');
  const declared = useDeclaredCollections(projectId, documents && allowed);
  return { documents, sqlReplaced: documents && (declared.data?.length ?? 0) > 0 };
}

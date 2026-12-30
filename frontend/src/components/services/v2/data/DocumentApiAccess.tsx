import type { ReactNode } from 'react';
import { useLiveProject } from '../../../../hooks/useLiveCollections';
import { LiveCollections } from '../../../project/v2/live/LiveCollections';

// API access of a DocumentDB project: its collections, then the SQL tables'
// rules for as long as the API still serves them (EXC-1372).
export function DocumentApiAccess({ projectId, children }: { readonly projectId: string; readonly children: ReactNode }) {
  const { sqlReplaced } = useLiveProject(projectId);
  return (
    <div className="flex min-w-0 flex-1 flex-col overflow-auto">
      <div className="p-3.5"><LiveCollections projectId={projectId} /></div>
      {!sqlReplaced && children}
    </div>
  );
}

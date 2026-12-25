import { useMemo, useState } from 'react';
import { useDocumentDatabases } from '../../../../hooks/useDocuments';
import { apiErrorMessage } from '../../../../api/documents';
import { CollectionSidebar } from '../../../documents/CollectionSidebar';
import { DocumentList } from '../../../documents/DocumentList';
import { IndexesPanel } from '../../../documents/IndexesPanel';
import { cn } from '../../../../utils/cn';
import type { DatabaseInstance } from '../../../../types';
import { EmptyView, ViewHead } from './MoreParts';

type Tab = 'documents' | 'indexes';
const TABS: readonly Tab[] = ['documents', 'indexes'];

// A list read before stays usable when reading it again fails.
function unreadState({ data, isError }: { data?: unknown; isError: boolean }) {
  if (data !== undefined) return undefined;
  return isError ? 'failed' : 'loading';
}

// The collections served over the MongoDB protocol: pick one, then browse its documents or its indexes.
export function DocumentsView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const isDocumentDb = project.documentDb === true;
  const databases = useDocumentDatabases(projectId, isDocumentDb);
  const [chosen, setChosen] = useState('');
  const [collection, setCollection] = useState('');
  const [tab, setTab] = useState<Tab>('documents');
  // The first database until one is chosen.
  const database = chosen || databases.data?.[0] || '';
  const collectionRef = useMemo(() => ({ projectId, database, collection }), [projectId, database, collection]);
  const unread = unreadState(databases);

  if (!isDocumentDb) return <EmptyView title="Documents are available for projects created with DocumentDB." />;
  return (
    <div data-testid="documents-page">
      <ViewHead title="Documents" description="Browse and edit the collections served over the MongoDB protocol." />
      {databases.isError && <p role="alert" className="mb-3 text-sm text-bad-text">{apiErrorMessage(databases.error)}</p>}
      <div className="flex flex-col gap-4 lg:flex-row">
        <CollectionSidebar sideClass="w-full lg:w-56 shrink-0" projectId={projectId} databases={databases.data ?? []} database={database} collection={collection} unread={unread}
          onDatabase={(name) => { setChosen(name); setCollection(''); }} onCollection={setCollection} />
        <section className="min-w-0 flex-1">
          {collection ? (
            <>
              <div role="tablist" aria-label="Collection views" className="mb-4 flex gap-1 border-b border-border-primary">
                {TABS.map((name) => (
                  <button key={name} type="button" role="tab" aria-selected={tab === name} onClick={() => setTab(name)}
                    className={cn('-mb-px border-b-2 px-3 py-2 text-sm capitalize', tab === name ? 'border-purple-500 text-text-primary' : 'border-transparent text-text-secondary hover:text-text-primary')}>{name}</button>
                ))}
              </div>
              {tab === 'documents' ? <DocumentList key={`${database}/${collection}`} collectionRef={collectionRef} /> : <IndexesPanel collectionRef={collectionRef} />}
            </>
          ) : !unread && <p className="text-sm text-text-secondary">Choose a collection.</p>}
        </section>
      </div>
    </div>
  );
}

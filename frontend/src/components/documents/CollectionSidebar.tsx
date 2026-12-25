import { useRef, useState } from 'react';
import { Loader2, Plus } from 'lucide-react';
import { InlineConfirm } from './InlineConfirm';
import { apiErrorMessage } from '../../api/documents';
import { useCreateCollection, useDocumentCollections, useDropCollection } from '../../hooks/useDocuments';
import { cn } from '../../utils/cn';
import { RoleGate } from '../shared/RoleGate';

interface CollectionSidebarProps {
  readonly projectId: string;
  readonly databases: readonly string[];
  readonly database: string;
  readonly collection: string;
  readonly onDatabase: (database: string) => void;
  readonly onCollection: (collection: string) => void;
  // The sidebar's width classes; the new console stacks it above the documents on a phone.
  readonly sideClass?: string;
  // Set while the list of databases is not known, so an empty one is never claimed.
  readonly unread?: 'loading' | 'failed';
}

const NO_DATABASE_LABEL = { loading: 'Loading…', failed: 'Could not be read', read: 'No databases yet' };

const inputClass = 'w-full px-2 py-1.5 rounded-md text-sm bg-surface-card border border-border-primary text-text-primary';

export function CollectionSidebar({ projectId, databases, database, collection, onDatabase, onCollection, sideClass = 'w-64', unread }: CollectionSidebarProps) {
  const collections = useDocumentCollections(projectId, database);
  const create = useCreateCollection(projectId, database);
  const drop = useDropCollection(projectId, database);
  const [newDatabase, setNewDatabase] = useState('');
  const [newCollection, setNewCollection] = useState('');
  const [error, setError] = useState<string | null>(null);

  // A second submit before the first answers would ask the server to create it twice.
  const creating = useRef(false);
  const createCollection = (event: React.FormEvent) => {
    event.preventDefault();
    const name = newCollection.trim();
    if (!name || !database || creating.current) return;
    creating.current = true;
    setError(null);
    create.mutate(name, {
      onSuccess: () => {
        setNewCollection('');
        onCollection(name);
      },
      onError: (err) => setError(apiErrorMessage(err)),
      onSettled: () => {
        creating.current = false;
      },
    });
  };

  const chooseNewDatabase = (event: React.FormEvent) => {
    event.preventDefault();
    if (newDatabase.trim()) {
      onDatabase(newDatabase.trim());
      setNewDatabase('');
    }
  };

  const dropCollection = (name: string) => {
    setError(null);
    drop.mutate(name, {
      onSuccess: () => {
        if (name === collection) onCollection('');
      },
      onError: (err) => setError(apiErrorMessage(err)),
    });
  };

  const knownDatabases = databases.includes(database) || !database ? databases : [...databases, database];

  return (
    <aside className={`${sideClass} flex-shrink-0 space-y-4`} data-testid="collection-sidebar">
      <label className="flex flex-col gap-1 text-xs font-medium text-text-secondary">
        <span>Database</span>
        <select aria-label="Database" value={database} onChange={(e) => onDatabase(e.target.value)} className={inputClass}>
          {knownDatabases.length === 0 && <option value="">{NO_DATABASE_LABEL[unread ?? 'read']}</option>}
          {knownDatabases.map((name) => (
            <option key={name} value={name}>
              {name}
            </option>
          ))}
        </select>
      </label>
      <form onSubmit={chooseNewDatabase} className="flex gap-1">
        <input
          aria-label="New database name"
          placeholder="New database"
          value={newDatabase}
          onChange={(e) => setNewDatabase(e.target.value)}
          className={inputClass}
        />
        <button type="submit" aria-label="Use new database" className="px-2 rounded-md border border-border-primary hover:bg-surface-hover">
          <Plus className="w-3.5 h-3.5" />
        </button>
      </form>

      <div>
        <h4 className="text-xs font-semibold uppercase tracking-wider text-text-tertiary mb-2">Collections</h4>
        {collections.isLoading && <Loader2 className="w-4 h-4 animate-spin text-text-tertiary" />}
        {collections.isError && (
          <p role="alert" className="text-sm text-red-400">
            {apiErrorMessage(collections.error)}
          </p>
        )}
        <ul className="space-y-0.5">
          {(collections.data ?? []).map((item) => (
            <li key={item.name} className="flex items-center justify-between gap-1">
              <button
                type="button"
                onClick={() => onCollection(item.name)}
                className={cn(
                  'flex-1 text-left truncate px-2 py-1.5 rounded-md text-sm',
                  item.name === collection ? 'bg-purple-500/10 text-purple-400' : 'text-text-secondary hover:bg-surface-hover',
                )}
              >
                {item.name}
              </button>
              <RoleGate projectId={projectId} need="developer" what="changing collections" quiet>
                <InlineConfirm
                  label={`Drop collection ${item.name}`}
                  question="Drop?"
                  busy={drop.isPending}
                  onConfirm={() => dropCollection(item.name)}
                />
              </RoleGate>
            </li>
          ))}
        </ul>
        {database && (
          <RoleGate projectId={projectId} need="developer" what="changing collections" className="block">
            <form onSubmit={createCollection} className="flex gap-1 mt-2">
              <input
                aria-label="New collection name"
                placeholder="New collection"
                value={newCollection}
                onChange={(e) => setNewCollection(e.target.value)}
                className={inputClass}
              />
              <button type="submit" aria-label="Create collection" disabled={create.isPending} className="px-2 disabled:opacity-50 rounded-md border border-border-primary hover:bg-surface-hover">
                <Plus className="w-3.5 h-3.5" />
              </button>
            </form>
          </RoleGate>
        )}
        {error && (
          <p role="alert" className="text-sm text-red-400 mt-2">
            {error}
          </p>
        )}
      </div>
    </aside>
  );
}

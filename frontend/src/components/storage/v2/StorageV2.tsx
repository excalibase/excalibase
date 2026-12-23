import { useState } from 'react';
import { useParams } from 'react-router-dom';
import { FolderPlus, Globe, KeyRound, Loader2, Lock } from 'lucide-react';
import { useBuckets } from '../../../hooks/useStorage';
import { useFeatureEnabled, useStorageOffered } from '../../../hooks/useDeploymentMode';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { serverErrorMessage } from '../../../utils/serverError';
import { cn } from '../../../utils/cn';
import { Button } from '../../Button';
import { Alert, PageHeader, ReadOnlyNote } from '../../ui/v2/PageParts';
import { S3AccessPanel } from '../S3AccessPanel';
import { NewBucketForm } from './NewBucketForm';
import { ObjectBrowserV2 } from './ObjectBrowserV2';

const itemClass = 'flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm';

interface StorageV2Props {
  // Opens this bucket first; the project view uses it to land on the card that was chosen.
  readonly initialBucket?: string;
  // Inside a service panel the panel's header names the page, so the page heading is left out.
  readonly embedded?: boolean;
}

// The project's file storage: buckets on the left, the chosen bucket's files beside them.
export function StorageV2({ initialBucket, embedded = false }: StorageV2Props = {}) {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const storage = useStorageOffered();
  const s3 = useFeatureEnabled('s3').enabled;
  const buckets = useBuckets(storage.offered && !storage.isLoading ? projectId : '');
  const { canDevelop, isLoading: roleLoading } = useProjectRole(projectId);
  const [chosen, setChosen] = useState<string | null>(initialBucket ?? null);
  const [creating, setCreating] = useState(false);
  const [showS3, setShowS3] = useState(false);

  const list = buckets.data ?? [];
  const current = list.find((bucket) => bucket.name === chosen) ?? (chosen === null ? list[0] : undefined);
  const choose = (name: string | null) => { setChosen(name); setShowS3(false); };

  if (!storage.offered) return <p className="text-sm text-text-secondary">File storage is not offered on this install.</p>;

  return (
    <div className="space-y-4" data-testid="storage-page">
      {!embedded && (
        <PageHeader title="Storage" description="Buckets of files for this project's apps."
          actions={canDevelop && <Button type="button" size="sm" onClick={() => setCreating(true)}><FolderPlus className="mr-1 inline h-4 w-4" aria-hidden="true" />New bucket</Button>} />
      )}
      {embedded && canDevelop && <Button type="button" size="sm" onClick={() => setCreating(true)}><FolderPlus className="mr-1 inline h-4 w-4" aria-hidden="true" />New bucket</Button>}
      {!roleLoading && !canDevelop && <ReadOnlyNote testId="storage-readonly">You are a Viewer on this project: you can browse and download files. Changing buckets and files needs the Developer role.</ReadOnlyNote>}
      {creating && canDevelop && <NewBucketForm projectId={projectId} onCancel={() => setCreating(false)} onCreated={(name) => { choose(name); setCreating(false); }} />}
      {buckets.error && <Alert>{serverErrorMessage(buckets.error, 'The buckets could not be loaded')}</Alert>}
      {buckets.isPending && <Loader2 className="mx-auto h-5 w-5 animate-spin text-purple-400" aria-label="Loading buckets" />}
      {buckets.data && list.length === 0 && <p className="py-8 text-center text-sm text-text-tertiary">No buckets yet.{canDevelop && ' Create one to start uploading files.'}</p>}
      {list.length > 0 && chosen !== null && !current && <output className="block text-sm text-text-secondary">{`The bucket "${chosen}" does not exist. Pick one from the list.`}</output>}
      {list.length > 0 && (
        <div className="flex flex-col gap-4 lg:flex-row">
          <nav aria-label="Bucket navigation" className="space-y-1 lg:w-56 lg:shrink-0">
            <ul aria-label="Buckets" className="space-y-1">
              {list.map((bucket) => (
                <li key={bucket.name}>
                  <button type="button" onClick={() => choose(bucket.name)} aria-current={!showS3 && current?.name === bucket.name ? 'true' : undefined}
                    className={cn(itemClass, !showS3 && current?.name === bucket.name ? 'bg-purple-500/10 text-text-primary' : 'text-text-secondary hover:bg-surface-hover')}>
                    {bucket.public ? <Globe className="h-3.5 w-3.5 shrink-0" aria-hidden="true" /> : <Lock className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
                    <span className="truncate">{bucket.name}</span>
                  </button>
                </li>
              ))}
            </ul>
            {s3 && <button type="button" onClick={() => setShowS3(true)} className={cn(itemClass, 'border-t border-border-primary pt-2 text-text-secondary hover:bg-surface-hover')}><KeyRound className="h-3.5 w-3.5" aria-hidden="true" />S3 access</button>}
          </nav>
          {showS3 && <div className="min-w-0 flex-1"><S3AccessPanel projectId={projectId} buckets={list} /></div>}
          {!showS3 && current && <ObjectBrowserV2 projectId={projectId} bucket={current} canWrite={canDevelop} onBucketDeleted={() => choose(null)} />}
        </div>
      )}
    </div>
  );
}

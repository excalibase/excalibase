import { useState } from 'react';
import type { CreatedS3Key } from '../../../api/s3Keys';
import { useBuckets } from '../../../hooks/useStorage';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { serverErrorMessage } from '../../../utils/serverError';
import { Spinner } from '../../containers/ContainerBits';
import { PanelFrame } from './PanelFrame';
import { tabsFor } from './panelState';
import { StorageAccessTab } from './storage/StorageAccessTab';
import { StorageObjectsTab } from './storage/StorageObjectsTab';
import { StorageSettingsTab } from './storage/StorageSettingsTab';

interface Props {
  readonly projectId: string;
  readonly bucketName: string;
  readonly tab: string;
  readonly onTab: (key: string) => void;
  readonly onClose: () => void;
}

function Waiting({ error, loaded, bucketName }: { readonly error: unknown; readonly loaded: boolean; readonly bucketName: string }) {
  if (error) return <p role="alert" className="text-sm text-bad-text">{serverErrorMessage(error, 'The bucket could not be loaded')}</p>;
  if (!loaded) return <Spinner />;
  return <p className="text-sm text-text-secondary">{`The bucket "${bucketName}" does not exist.`}</p>;
}

// One bucket as a service: its objects, who can reach it, and its settings.
export function StoragePanel({ projectId, bucketName, tab, onTab, onClose }: Props) {
  const buckets = useBuckets(projectId);
  const { canDevelop, isLoading: roleLoading } = useProjectRole(projectId);
  const [created, setCreated] = useState<CreatedS3Key | null>(null);
  const bucket = buckets.data?.find((b) => b.name === bucketName);
  if (buckets.error || roleLoading || !bucket) {
    return (
      <PanelFrame title={bucketName || 'Storage'} subtitle="Storage bucket" onClose={onClose} idPrefix="storage">
        <Waiting error={buckets.error} loaded={buckets.data !== undefined && !roleLoading} bucketName={bucketName} />
      </PanelFrame>
    );
  }
  const status = bucket.public ? { label: 'Public', tone: 'warning' as const } : { label: 'Private', tone: 'neutral' as const };
  return (
    <PanelFrame title={bucket.name} subtitle="Storage bucket" status={status} tabsLabel="Storage" tabs={tabsFor('storage')} tab={tab} onTab={onTab} onClose={onClose} idPrefix="storage" held={created !== null}>
      {tab === 'access' && <StorageAccessTab projectId={projectId} bucket={bucket} canWrite={canDevelop} created={created} onCreated={setCreated} />}
      {tab === 'settings' && <StorageSettingsTab projectId={projectId} bucket={bucket} canWrite={canDevelop} onDeleted={onClose} />}
      {tab !== 'access' && tab !== 'settings' && <StorageObjectsTab projectId={projectId} bucket={bucket} canWrite={canDevelop} />}
    </PanelFrame>
  );
}

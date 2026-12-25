import type { ProjectEndpoint } from '../../../../api/projectEndpoint';
import { useCredentials } from '../../../../hooks/useProvisioning';
import { useHostsApps } from '../../../../hooks/useHostsApps';
import { useProjectRead } from '../../../../hooks/useProjectGate';
import { MongoStrings } from '../../../ConnectionStrings';
import { ConnectCard, Note } from './ConnectCard';

// The way in a DocumentDB project was created for, so it comes first and open.
export function MongoCard({ projectId, endpoint }: { readonly projectId: string; readonly endpoint?: ProjectEndpoint }) {
  const { data: credentials, isPending, error } = useCredentials(projectId);
  const hostsApps = useHostsApps(projectId);
  const read = useProjectRead(projectId, 'admin');
  if (read.blocked) return null;
  return (
    <ConnectCard title="Connect with MongoDB">
      {isPending && <span className="h-10 animate-pulse rounded-md bg-bg-tertiary" />}
      {(error || (!isPending && !credentials)) && <p role="alert" className="text-bad-text">The connection string could not be read. Reload to try again.</p>}
      {credentials && <MongoStrings projectId={projectId} endpoint={endpoint} credentials={credentials} hostsApps={hostsApps} />}
      {credentials && hostsApps && endpoint && !endpoint.singleHost && !endpoint.publicEnabled && <Note>Open the public port below to get the address.</Note>}
      <Note>The password is shown once, when you create the database or reset it.</Note>
    </ConnectCard>
  );
}

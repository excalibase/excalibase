import { useProjectEndpoint } from '../../../../api/projectEndpoint';
import { ConnectCard, Note } from './ConnectCard';
import { CopyRow } from './CopyRow';
import { useRefusedByRole } from '../../../../hooks/useProjectGate';

// Database name, user and port as the control plane reports them. The port exists only
// once the public port is open, so until then it is not shown at all.
interface ConnectionDetailsProps {
  readonly projectId: string;
  readonly documentDb?: boolean;
  // Postgres only: a table made in Studio is the platform login's to alter (EXC-1334).
  readonly studioTablesNote?: boolean;
}

export function ConnectionDetailsCard({ projectId, documentDb = false, studioTablesNote = false }: ConnectionDetailsProps) {
  const endpoint = useProjectEndpoint(projectId);
  const data = endpoint.data;
  const refused = useRefusedByRole(projectId, endpoint.error);
  if (refused) return null;
  if (endpoint.isPending) return <ConnectCard title="Connection details"><span className="h-16 animate-pulse rounded-md bg-bg-tertiary" /></ConnectCard>;
  if (!data) return <ConnectCard title="Connection details"><p role="alert" className="text-bad-text">The connection details could not be read. Reload to try again.</p></ConnectCard>;
  return (
    <ConnectCard title="Connection details">
      <CopyRow label="Database name" value={data.database} />
      <CopyRow label="Username" value={data.username} />
      {documentDb && data.publicEnabled && data.mongo?.available && data.mongo.port && <CopyRow label="MongoDB port" value={String(data.mongo.port)} />}
      {data.publicEnabled && data.available && <CopyRow label={documentDb ? 'PostgreSQL port' : 'Port'} value={String(data.port)} />}
      <Note>
        Apps in this project use the <code className="text-text-primary">DATABASE_URL</code> reference, so there is no address to copy for them.
        {!(data.publicEnabled && data.available) && ' The port for your laptop or other tools appears once you open the public port below.'}
      </Note>
      {studioTablesNote && <Note>A migration tool that connects with these details gets &quot;must be owner&quot; when it alters a table made in Studio: change that table in Studio.</Note>}
    </ConnectCard>
  );
}

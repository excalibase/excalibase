import { useProjectEndpoint } from '../../../api/projectEndpoint';
import { ConnectionStrings } from '../../ConnectionStrings';
import { PublicPortCard } from '../../PublicPortCard';
import { SshTunnelCard } from '../../sshkeys/SshTunnelCard';
import { ReadAddressCard } from '../../ReadAddressCard';
import { isMySQLProject } from '../../../utils/engine';
import type { DatabaseInstance } from '../../../types';
import { ConnectApiCard } from './connect/ConnectApiCard';
import { ConnectCard } from './connect/ConnectCard';
import { ConnectionDetailsCard } from './connect/ConnectionDetailsCard';
import { MigrationToolsCard } from './connect/MigrationToolsCard';
import { MongoCard } from './connect/MongoCard';
import { MysqlLine } from './connect/MysqlLine';
import { PasswordCard } from './connect/PasswordCard';
import { PsqlLine } from './connect/PsqlLine';
import { RoleHidden } from '../../shared/RoleHidden';
import { useProjectRead } from '../../../hooks/useProjectGate';
import { useRefusedParts } from '../../../hooks/useRefusedParts';

// On a DocumentDB project psql is the second way in, and is said to be.
function PostgresWay({ named, children }: { readonly named: boolean; readonly children: React.ReactNode }) {
  if (!named) return children;
  return (
    <div className="mt-3">
      <p className="text-xs font-semibold text-text-primary">PostgreSQL way: the same data, with psql</p>
      {children}
    </div>
  );
}

// How to reach the database, one card per way in. The public port, the password reset and the
// read address are the same components the project's Settings page uses, so what they show and
// withhold is the same: no cluster address, no stored password, and a public port that only the
// allowed IP addresses can use.
export function DbConnectTab({ project }: { readonly project: DatabaseInstance }) {
  const endpoint = useProjectEndpoint(project.projectId);
  const mysql = isMySQLProject(project);
  const credentials = useProjectRead(project.projectId, 'admin');
  const refused = useRefusedParts(project.projectId, { database: true, readAddress: true, origins: false });
  const documentDb = !mysql && project.documentDb === true;
  const psql = <PsqlLine endpoint={endpoint.data} />;
  return (
    <div className="space-y-4" data-testid="db-connect">
      <RoleHidden projectId={project.projectId} admin="Connection details" refused={refused} />
      {documentDb && <MongoCard projectId={project.projectId} endpoint={endpoint.data} />}
      <ConnectApiCard projectId={project.projectId} />
      <ConnectionDetailsCard projectId={project.projectId} documentDb={documentDb} studioTablesNote={!mysql} />
      <ConnectCard title="From your apps in this project">
        <p className="text-text-tertiary">Apps get <code className="text-text-primary">DATABASE_URL</code> automatically. Nothing to copy.</p>
      </ConnectCard>
      <PublicPortCard
        projectId={project.projectId}
        status={project.status}
        footer={mysql ? <MysqlLine projectId={project.projectId} endpoint={endpoint.data} /> : <PostgresWay named={documentDb && !endpoint.data?.singleHost}>{psql}</PostgresWay>}
      />
      <MigrationToolsCard endpoint={endpoint.data} />
      <PasswordCard projectId={project.projectId} />
      <SshTunnelCard projectId={project.projectId} />
      <div className="empty:hidden">
        <ReadAddressCard projectId={project.projectId} status={project.status} />
      </div>
      {!credentials.blocked && <details className="rounded-[10px] border border-border-primary bg-surface-card p-3.5 text-[13px]">
        <summary className="cursor-pointer font-semibold text-text-primary">Connection strings</summary>
        <div className="mt-3">
          <ConnectionStrings projectId={project.projectId} documentDb={documentDb} mongoShownAbove={documentDb} endpoint={endpoint.data} />
        </div>
      </details>}
    </div>
  );
}

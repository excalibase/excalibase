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
import { MysqlLine } from './connect/MysqlLine';
import { PasswordCard } from './connect/PasswordCard';
import { PsqlLine } from './connect/PsqlLine';
import { RoleHidden } from '../../shared/RoleHidden';
import { useProjectRead } from '../../../hooks/useProjectGate';

// How to reach the database, one card per way in. The public port, the password reset and the
// read address are the same components the project's Settings page uses, so what they show and
// withhold is the same: no cluster address, no stored password, and a public port that only the
// allowed IP addresses can use.
export function DbConnectTab({ project }: { readonly project: DatabaseInstance }) {
  const endpoint = useProjectEndpoint(project.projectId);
  const mysql = isMySQLProject(project);
  const credentials = useProjectRead(project.projectId, 'admin');
  return (
    <div className="space-y-4" data-testid="db-connect">
      <RoleHidden projectId={project.projectId} admin="Connection details" developer="The public port and the read-only address" />
      {!mysql && <ConnectApiCard projectId={project.projectId} />}
      <ConnectionDetailsCard projectId={project.projectId} />
      <ConnectCard title="From your apps in this project">
        <p className="text-text-tertiary">Apps get <code className="text-text-primary">DATABASE_URL</code> automatically. Nothing to copy.</p>
      </ConnectCard>
      <PublicPortCard
        projectId={project.projectId}
        status={project.status}
        footer={mysql ? <MysqlLine projectId={project.projectId} endpoint={endpoint.data} /> : <PsqlLine endpoint={endpoint.data} />}
      />
      <PasswordCard projectId={project.projectId} />
      <SshTunnelCard projectId={project.projectId} />
      <div className="empty:hidden">
        <ReadAddressCard projectId={project.projectId} status={project.status} />
      </div>
      {!credentials.blocked && <details className="rounded-[10px] border border-border-primary bg-surface-card p-3.5 text-[13px]">
        <summary className="cursor-pointer font-semibold text-text-primary">Connection strings</summary>
        <div className="mt-3">
          <ConnectionStrings projectId={project.projectId} documentDb={!mysql && project.documentDb === true} endpoint={endpoint.data} />
        </div>
      </details>}
    </div>
  );
}

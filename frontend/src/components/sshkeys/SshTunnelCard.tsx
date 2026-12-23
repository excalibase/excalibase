import { Link } from 'react-router-dom';
import { useProjectEndpoint } from '../../api/projectEndpoint';
import { SSH_KEYS_PATH } from '../../api/sshKeys';
import { useSetSshTunnel, useSshTunnel, type SshTunnel } from '../../api/sshTunnel';
import { useProjectRead } from '../../hooks/useProjectGate';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { serverErrorMessage } from '../../utils/serverError';
import { Alert } from '../ui/v2/PageParts';
import { ConnectCard, NEUTRAL_BADGE, Note, OK_BADGE } from '../services/v2/connect/ConnectCard';
import { SshTunnelSteps } from './SshTunnelSteps';

const TITLE = 'SSH tunnel';

const refused = (err: unknown): boolean => [403, 404].includes((err as { response?: { status?: number } } | null)?.response?.status ?? 0);

type Change = ReturnType<typeof useSetSshTunnel>;

function Switch({ tunnel, change }: { readonly tunnel: SshTunnel; readonly change: Change }) {
  const set = (enabled: boolean, tunnelIgnoresAllowList: boolean) => change.mutate({ enabled, tunnelIgnoresAllowList });
  // Turning on needs an address to connect to; turning off is always offered.
  const canTurnOn = tunnel.access?.status !== 'not_configured';
  if (!tunnel.enabled) {
    return canTurnOn
      ? <button type="button" className="pri self-start" disabled={change.isPending} onClick={() => set(true, false)}>Turn SSH tunnels on</button>
      : null;
  }
  return (
    <div className="flex flex-col gap-2">
      <label className="flex items-start gap-2">
        <input type="checkbox" className="mt-0.5" checked={tunnel.tunnelIgnoresAllowList} disabled={change.isPending}
          onChange={(event) => set(true, event.target.checked)} />
        <span>Let tunnels skip the IP allow list<span className="block text-xs text-text-tertiary">Off: a tunnel is allowed only from the addresses on the list, when you have one.</span></span>
      </label>
      <button type="button" className="btn self-start" disabled={change.isPending} onClick={() => set(false, false)}>Turn SSH tunnels off</button>
      <Note>Turning tunnels off closes the ones that are open within about 30 seconds.</Note>
    </div>
  );
}

function Body({ projectId, tunnel, change }: { readonly projectId: string; readonly tunnel: SshTunnel; readonly change: Change }) {
  const endpoint = useProjectEndpoint(projectId);
  const access = tunnel.access;
  return (
    <>
      <p className="text-text-secondary">
        A tunnel lets tools on your computer reach this database through SSH, without a public port. It goes to the database only: it is not a shell, and it does not log you in to a server or to your apps.
      </p>
      {change.isError && <Alert>{serverErrorMessage(change.error, 'Could not change the switch')}</Alert>}
      {access?.status === 'not_configured' && <p role="status" className="text-warn-text">SSH is not set up on this installation yet.</p>}
      {access?.status === 'unavailable' && <p role="status" className="text-warn-text">The SSH details cannot be read right now. Try again in a moment.</p>}
      {tunnel.canChange
        ? <Switch tunnel={tunnel} change={change} />
        : !tunnel.enabled && <p className="text-text-secondary">SSH tunnels are off. Only a project admin can turn them on.</p>}
      {tunnel.enabled && access?.status === 'ready' && (
        <>
          <p>First, <Link to={SSH_KEYS_PATH} className="text-purple-400 hover:text-purple-300">add your SSH key</Link> to your account. You do that once.</p>
          <SshTunnelSteps projectId={projectId} access={access} username={endpoint.data?.username} database={endpoint.data?.database} />
        </>
      )}
    </>
  );
}

function TunnelCard({ projectId }: { readonly projectId: string }) {
  // The server answers the switch to a Developer and above; a lower role is not asked for.
  const read = useProjectRead(projectId, 'developer');
  const tunnel = useSshTunnel(projectId, read.ask);
  const change = useSetSshTunnel(projectId);
  // A role that may not read the switch is shown nothing, like any part of the project it cannot see.
  if (read.blocked || (tunnel.isError && refused(tunnel.error))) return null;
  const data = tunnel.data;
  const badge = data && <span className={data.enabled ? OK_BADGE : NEUTRAL_BADGE}>{data.enabled ? 'On' : 'Off'}</span>;
  return (
    <ConnectCard title={TITLE} aside={badge}>
      {tunnel.isLoading && <span className="h-16 animate-pulse rounded-md bg-bg-tertiary" />}
      {tunnel.isError && <p role="alert" className="text-bad-text">The SSH tunnel settings could not be read. Reload to try again.</p>}
      {data && <Body projectId={projectId} tunnel={data} change={change} />}
    </ConnectCard>
  );
}

// Nothing at all, and no request, on an install without the bastion.
export function SshTunnelCard({ projectId }: { readonly projectId: string }) {
  const offered = useFeatureEnabled('sshbastion');
  return offered.enabled ? <TunnelCard projectId={projectId} /> : null;
}

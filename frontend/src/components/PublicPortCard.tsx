import { useState } from 'react';
import { Globe, Loader2, Lock } from 'lucide-react';
import { useProjectEndpoint, useSetProjectEndpointPublic } from '../api/projectEndpoint';
import { useAllowedSources } from '../api/allowedSources';
import { refusalMessage } from '../api/clusterSettings';
import { serverErrorMessage, serverErrorStatus } from '../utils/serverError';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import { useJustOpened } from '../hooks/useJustOpened';
import { DatabaseAllowList } from './DatabaseAllowList';
import { DatabaseBans } from './DatabaseBans';
import { Button } from './Button';
import { SshTunnelNote } from './SshTunnelNote';
import { useRefusedByRole } from '../hooks/useProjectGate';

interface PublicPortCardProps {
  readonly projectId: string;
  readonly status: string;
  // Under the port's controls: the command that connects once it is open.
  readonly footer?: React.ReactNode;
}

const PRIVATE_DEFAULT =
  'Private by default: the database answers only inside this project, which is where the API and anything you host beside it connect. ' +
  'It is a raw, password-protected port with no application in front of it, so a public port is opt-in.';

// Any other 503 is a break that passes, never an install without public ports.
const notOffered = (error: unknown): boolean =>
  serverErrorStatus(error) === 503 && serverErrorMessage(error, '').includes('not configured');

// PublicPortCard opens or closes the database's public port (EXC-410). The
// control plane decides everything; the card shows its answer or its refusal.
export function PublicPortCard({ projectId, status, footer }: PublicPortCardProps) {
  const endpoint = useProjectEndpoint(projectId);
  const change = useSetProjectEndpointPublic(projectId);
  const justOpened = useJustOpened(change.isSuccess && change.variables);
  const [confirming, setConfirming] = useState(false);
  const active = status === 'ACTIVE';
  const offered = endpoint.data?.publicOffered !== false;
  const current = offered ? endpoint.data : undefined;
  const canChange = current?.canChange === true;
  const bansOn = useFeatureEnabled('dbguard').enabled;
  const ipv6On = useFeatureEnabled('dbipv6').enabled;
  const sources = useAllowedSources(projectId, !!current);
  const access = sources.data?.access;
  const refused = useRefusedByRole(projectId, endpoint.error);
  if (refused) return null;
  if (current?.singleHost)
    return (
      <SingleHostPort host={current.host} port={current.port} available={current.available}>
        <DatabaseAllowList projectId={projectId} />
        {bansOn && <DatabaseBans projectId={projectId} />}
      </SingleHostPort>
    );
  // Opening a port nobody has scoped is refused by the server (EXC-665).
  const needsChoice = access === 'unset' && !current?.publicEnabled;

  const toggle = () => {
    if (!current) return;
    if (current.publicEnabled) {
      change.mutate(false);
      return;
    }
    setConfirming(true);
  };

  const open = () => {
    setConfirming(false);
    change.mutate(true);
  };

  return (
    <section
      aria-label="From the internet"
      className="rounded-[10px] border border-border-primary bg-surface-card p-3.5"
      data-testid="public-port-card"
    >
      <div className="mb-2 flex items-center gap-2">
        <h3 className="text-[13px] font-semibold text-text-primary">From the internet</h3>
        {current && (
          <span className={`ml-auto rounded-full border px-2 py-0.5 text-xs ${current.publicEnabled ? 'border-warn-border bg-warn-surface text-warn-text' : 'border-border-secondary text-text-secondary'}`}>
            {current.publicEnabled ? 'On' : 'Off'}
          </span>
        )}
      </div>
      <p className="text-xs text-text-secondary mb-3">{PRIVATE_DEFAULT}</p>

      {endpoint.isLoading && <Loader2 className="w-4 h-4 animate-spin" />}
      {(endpoint.isError || !offered) && (
        <p className="text-xs text-text-tertiary" data-testid="public-port-unavailable">
          {!offered || notOffered(endpoint.error)
            ? 'Public database ports are not offered here.'
            : serverErrorMessage(endpoint.error, 'The public port could not be read')}
        </p>
      )}
      {current && (
        <div className="flex items-center justify-between gap-4">
          <p
            className="flex items-center gap-2 text-sm text-text-primary"
            data-testid="public-port-state"
          >
            {current.publicEnabled ? (
              <>
                <Globe className="w-4 h-4 text-amber-400" />
                Open at{' '}
                <code className="font-mono text-xs">
                  {current.host}:{current.port}
                </code>
                {ipv6On && current.ipv6Address && (
                  <span className="text-xs text-text-secondary" data-testid="public-port-ipv6">
                    IPv6 <code className="font-mono">{current.ipv6Address}</code>
                  </span>
                )}
                {!current.available && (
                  <span className="text-xs text-text-tertiary">(not answering right now)</span>
                )}
              </>
            ) : (
              <>
                <Lock className="w-4 h-4 text-green-400" /> Private — no public port
              </>
            )}
          </p>
          {canChange && (
            <button
              type="button"
              className="btn"
              disabled={!active || change.isPending || confirming || needsChoice}
              onClick={toggle}
              data-testid="public-port-toggle"
            >
              {current.publicEnabled ? 'Close public port' : 'Open public port'}
            </button>
          )}
        </div>
      )}
      {current && justOpened && (
        <p className="text-xs text-text-tertiary mt-2" data-testid="public-port-just-opened">
          Just opened. It can take up to 30 seconds before the first connection works.
        </p>
      )}
      {current && canChange && needsChoice && (
        <p className="text-xs text-text-tertiary mt-2">Choose who may connect below before opening the port.</p>
      )}
      {current && canChange && !active && (
        <p className="text-xs text-text-tertiary mt-2">
          The project must be active before its port can change.
        </p>
      )}
      {current && !canChange && (
        <p className="text-xs text-text-tertiary mt-2" data-testid="public-port-admin-only">
          Only an org admin or owner can open or close the public port.
        </p>
      )}
      {confirming && (
        <div className="mt-3 rounded-md border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-text-primary">
          <p>
            {access === 'listed'
              ? "Only the addresses listed under Who may connect will be able to reach this database's login."
              : "Anyone on the internet will be able to reach this database's login."}{' '}
            Only open it when a tool outside the platform needs a direct connection. Only org admins
            and owners can do this.
          </p>
          <div className="mt-2 flex gap-2">
            <Button size="sm" variant="danger" onClick={open} data-testid="public-port-confirm">
              Open public port
            </Button>
            <Button size="sm" variant="secondary" onClick={() => setConfirming(false)}>
              Cancel
            </Button>
          </div>
        </div>
      )}
      {change.isError && (
        <p role="alert" className="text-xs text-color-error mt-2">
          {refusalMessage(change.error)}
        </p>
      )}
      {current && <DatabaseAllowList projectId={projectId} />}
      {current && bansOn && <DatabaseBans projectId={projectId} />}
      {footer}
    </section>
  );
}

// A single host publishes the port on its own loopback when the database
// container is created; there is nothing to open or close (EXC-576).
function SingleHostPort({
  host,
  port,
  available,
  children,
}: {
  readonly host: string;
  readonly port: number;
  readonly available: boolean;
  readonly children?: React.ReactNode;
}) {
  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4" data-testid="public-port-card">
      <h4 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-2">
        <Lock className="w-4 h-4" /> Database port
      </h4>
      <p className="text-sm text-text-primary mb-2" data-testid="public-port-state">
        {available ? (
          <>
            On this host only, at <code className="font-mono text-xs">{host}:{port}</code>
          </>
        ) : (
          'Not answering right now: the database is not running.'
        )}
      </p>
      {available && <SshTunnelNote port={port} />}
      {children}
    </div>
  );
}

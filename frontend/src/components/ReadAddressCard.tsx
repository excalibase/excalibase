import { BookOpen, Loader2 } from 'lucide-react';
import { useReadAddress, useSetReadAddress, type ReadAddress } from '../api/readAddress';
import { refusalMessage } from '../api/clusterSettings';
import { useHostsApps } from '../hooks/useHostsApps';
import { useJustOpened } from '../hooks/useJustOpened';
import { Button } from './Button';
import { AppsConnectionNote } from './AppsConnectionNote';
import { useProjectRead } from '../hooks/useProjectGate';

interface ReadAddressCardProps {
  readonly projectId: string;
  readonly status: string;
}

const LAG_NOTE =
  'Replicas apply each change after the primary commits it: usually within a second, much longer under heavy load. ' +
  'A read here can miss a recent write, a deleted row or a revoked permission until the replica catches up. ' +
  'Read your own recent writes from the main address.';

const NOT_ACCESS_CONTROL =
  'New connections reach replicas only, which refuse writes. A session kept open across a failover or upgrade can end up ' +
  'on the new primary, and the same user writes through the main address: this is a route for reads, not an access control.';

const ONE_COPY = 'This database runs one copy, so there is no replica to read from.';


const ADD_COPIES = ' An Admin can add replicas on the Settings tab, under Size, plan and Postgres settings, by changing copies.';

const SINGLE_HOST =
  'A single host runs one copy of the database, so there is no replica to read from. ' +
  'Read replicas need a multi-server installation with a server per copy.';

// ReadAddressCard shows the database's read-only address to its replicas and
// opens or closes its public port (EXC-666). Hidden while the flag is off.
export function ReadAddressCard({ projectId, status }: ReadAddressCardProps) {
  const readAddress = useReadAddress(projectId, true);
  const read = useProjectRead(projectId, 'developer');
  if (read.blocked) return null;

  return (
    <div
      className="rounded-lg border border-border-primary bg-surface-card p-4"
      data-testid="read-address-card"
    >
      <h4 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-2">
        <BookOpen className="w-4 h-4" /> Read-only address
      </h4>
      {readAddress.isLoading && <Loader2 className="w-4 h-4 animate-spin" />}
      {readAddress.isError && (
        <p className="text-xs text-text-tertiary" data-testid="read-address-error">
          The read address could not be read: {refusalMessage(readAddress.error)}
        </p>
      )}
      {readAddress.data && (
        <ReadAddressBody projectId={projectId} status={status} view={readAddress.data} />
      )}
    </div>
  );
}

function ReadAddressBody({
  projectId,
  status,
  view,
}: {
  readonly projectId: string;
  readonly status: string;
  readonly view: ReadAddress;
}) {
  const hostsApps = useHostsApps(projectId);
  if (view.reason === 'single-host' || view.singleHost) {
    return (
      <p className="text-xs text-text-secondary" data-testid="read-address-none">
        {SINGLE_HOST}
      </p>
    );
  }
  if (view.reason === 'one-copy' && !view.enabled) {
    return (
      <p className="text-xs text-text-secondary" data-testid="read-address-none">
        {ONE_COPY}
        {view.engine !== 'mysql' && <span data-testid="read-address-add-copies">{ADD_COPIES}</span>}
      </p>
    );
  }
  return (
    <>
      <p className="text-xs text-text-secondary mb-2" data-testid="read-address-replicas">
        {view.replicas === 0
          ? 'No replica is serving right now, so this address refuses connections.'
          : `${view.replicas} ${view.replicas === 1 ? 'replica serves' : 'replicas serve'} reads.`}
      </p>
      {hostsApps && (
        <div className="mb-2">
          <AppsConnectionNote />
        </div>
      )}
      {view.username && <ReadLogin view={view} />}
      <PublicReadPort projectId={projectId} status={status} view={view} />
      <p className="text-xs text-text-tertiary mt-3" data-testid="read-address-lag">
        {LAG_NOTE}
      </p>
      <p className="text-xs text-text-tertiary mt-2" data-testid="read-address-not-acl">
        {NOT_ACCESS_CONTROL}
      </p>
    </>
  );
}

function ReadLogin({ view }: { readonly view: ReadAddress }) {
  return (
    <p className="text-xs text-text-secondary mb-2" data-testid="read-address-login">
      Sign in as <code className="font-mono">{view.username}</code>
      {view.readOnlyLogin
        ? ', a login that can only read. Reset the password under the connection details to get new credentials.'
        : ', the database owner.'}
    </p>
  );
}

function PublicReadPort({
  projectId,
  status,
  view,
}: {
  readonly projectId: string;
  readonly status: string;
  readonly view: ReadAddress;
}) {
  const change = useSetReadAddress(projectId);
  const justOpened = useJustOpened(change.isSuccess && change.variables);
  if (!view.publicOffered) {
    return (
      <p className="text-xs text-text-tertiary">
        This installation does not offer public database ports.
      </p>
    );
  }
  const active = status === 'ACTIVE';
  const canOpen = view.publicOpen && view.replicas > 0;
  return (
    <div>
      <div className="flex items-center justify-between gap-4">
        <p className="text-sm text-text-primary" data-testid="read-address-public">
          {view.enabled ? (
            <>
              Public read port at{' '}
              <code className="font-mono text-xs">
                {view.host}:{view.port}
              </code>
              {!view.available && (
                <span className="text-xs text-text-tertiary"> (not answering right now)</span>
              )}
            </>
          ) : (
            'No public read port'
          )}
        </p>
        {view.canChange && (view.enabled || canOpen) && (
          <Button
            size="sm"
            variant={view.enabled ? 'secondary' : 'primary'}
            disabled={(!active && !view.enabled) || change.isPending}
            onClick={() => change.mutate(!view.enabled)}
            data-testid="read-address-toggle"
          >
            {view.enabled ? 'Close read port' : 'Open read port'}
          </Button>
        )}
      </div>
      {justOpened && (
        <p className="text-xs text-text-tertiary mt-2" data-testid="read-address-just-opened">
          Just opened. It can take up to 30 seconds before the first connection works.
        </p>
      )}
      {!view.enabled && !view.publicOpen && (
        <p className="text-xs text-text-tertiary mt-2" data-testid="read-address-needs-public">
          Open the public database port first; the read port sits beside it.
        </p>
      )}
      {!view.canChange && (
        <p className="text-xs text-text-tertiary mt-2" data-testid="read-address-admin-only">
          Only an org admin or owner can open or close the read port.
        </p>
      )}
      {change.isError && (
        <p role="alert" className="text-xs text-color-error mt-2">
          {refusalMessage(change.error)}
        </p>
      )}
    </div>
  );
}

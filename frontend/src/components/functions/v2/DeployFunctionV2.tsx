import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { useEdgeFunctions, useRuntimeStatus } from '../../../hooks/useEdgeFunctions';
import { useFunctionsOffered } from '../../../hooks/useDeploymentMode';
import type { EdgeFunction } from '../../../types/edgefn';
import { Badge, type BadgeTone } from '../../ui/v2/Badge';
import { PageHeader } from '../../ui/v2/PageParts';
import { PAGE_CONTAINER_CLASS } from '../../ui/v2/pageStyles';
import { DeployForm } from './DeployForm';
import { ExistingFunctions } from './ExistingFunctions';
import { FUNCTIONS_STAGE } from '../../../utils/stage';

// What every surface says when this install runs no function runtime (EXC-965).
const FUNCTIONS_UNAVAILABLE = 'functions are not available here';

function runtimeTone(status: string | undefined, healthy: boolean | undefined): BadgeTone {
  if (healthy) return 'ok';
  return status === 'restarting' || status === 'starting' ? 'warn' : 'bad';
}

function Links({ projectId }: { readonly projectId: string }) {
  const panel = (tab: string) => `/project/${projectId}?service=functions&tab=${tab}`;
  return (
    <nav aria-label="Function pages" className="flex flex-wrap items-center gap-2">
      <Link to={panel('functions')} className="btn">All functions</Link>
      <Link to={panel('logs')} className="btn">Logs</Link>
      <Link to={panel('secrets')} className="btn">Secrets and outbound hosts</Link>
    </nav>
  );
}

function Deploying({ projectId }: { readonly projectId: string }) {
  const { data: runtime } = useRuntimeStatus(projectId);
  const [editing, setEditing] = useState<EdgeFunction | null>(null);
  // Kept here, not in the form: a redeploy puts the form back to a new function, which remounts it.
  const [done, setDone] = useState<string | null>(null);
  const functions = useEdgeFunctions(projectId);
  const edit = (fn: EdgeFunction) => { setDone(null); setEditing(fn); };
  // Read again first: the function may be newer than the list below.
  const open = async (id: string) => {
    const fn = (await functions.refetch()).data?.find((one) => one.id === id);
    if (fn) edit(fn);
  };
  return (
    <div data-testid="edge-functions-page" className={PAGE_CONTAINER_CLASS}>
      <PageHeader
        title="Deploy a function"
        mark={FUNCTIONS_STAGE}
        description="Write a function's files and send them to the project's function runtime."
        actions={<Links projectId={projectId} />}
      />
      <p data-testid="runtime-status" className="flex items-center gap-2 text-xs text-text-tertiary">
        <Badge tone={runtimeTone(runtime?.status, runtime?.healthy)}>Runtime {runtime?.status ?? 'unknown'}</Badge>
      </p>
      {done && (
        <p data-testid="deploy-done" role="status" className="rounded-lg border border-ok-border bg-ok-surface px-3 py-2 text-[13px] text-ok-text">
          Deployed {done}.{' '}
          <Link to={`/project/${projectId}?service=functions&tab=functions`} className="underline">Open it in the Functions panel</Link>
        </p>
      )}
      <DeployForm key={editing?.id ?? 'new'} projectId={projectId} editing={editing} onNew={() => setEditing(null)} onDone={setDone} onOpen={(id) => { void open(id); }} />
      <ExistingFunctions projectId={projectId} editingId={editing?.id ?? null} onEdit={edit} />
    </div>
  );
}

// The Deploy function page of the canvas: the deploy form, and a way to open a deployed function's source.
// Logs, secrets, outbound hosts, invoking and deleting are in the Functions panel on the services canvas.
export function DeployFunctionV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const { offered, isLoading } = useFunctionsOffered();
  if (isLoading) return null;
  if (!offered) {
    return (
      <div data-testid="functions-unavailable" className="mx-auto max-w-2xl rounded-lg border border-dashed border-border-secondary p-6 text-sm text-text-secondary">
        <p className="font-medium text-text-primary">{FUNCTIONS_UNAVAILABLE}</p>
        <p className="mt-1">No function runtime is set up, so functions cannot be deployed or called.</p>
      </div>
    );
  }
  return <Deploying projectId={projectId} />;
}

import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useSdkKeys } from '../../../../api/sdkKeys';
import { useApiUrl } from '../../../../hooks/useDeploymentMode';
import { useColumns, useTables } from '../../../../hooks/useSchemaTables';
import { GraphqlNameHint } from '../../../GraphqlNameHint';
import { connectEndpoints, curlSnippet, sdkInstall, sdkSnippet } from '../../../../utils/connectSnippets';
import { cn } from '../../../../utils/cn';
import { useProjectGate } from '../../../../hooks/useProjectGate';
import { RoleReason } from '../../../shared/RoleGate';
import { ConnectCard, Note, WARN_BADGE } from './ConnectCard';
import { CopyButton, CopyRow } from './CopyRow';

type Snippet = 'curl' | 'sdk';

function KeyState({ projectId }: { readonly projectId: string }) {
  const keys = useSdkKeys(projectId);
  const mayCreate = useProjectGate(projectId, 'developer', 'creating a publishable key').allowed;
  const publishable = keys.data?.filter((key) => key.keyType === 'publishable').length;
  let state: React.ReactNode = <span className="text-text-tertiary">Checking…</span>;
  if (keys.isError) state = <span className="text-bad-text">Could not read the keys</span>;
  else if (publishable === 0) state = <span className="text-warn-text">None yet</span>;
  else if (publishable !== undefined) state = <span>{publishable} {publishable === 1 ? 'key' : 'keys'}</span>;
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span className="w-28 shrink-0 text-text-tertiary">Publishable key</span>
      {state}
      {publishable === 0 && mayCreate && <Link to={`/project/${projectId}/api-keys`} className="pri ml-auto !text-white">Create a publishable key</Link>}
      {publishable === 0 && <RoleReason projectId={projectId} need="developer" what="creating a publishable key" />}
    </div>
  );
}

// The GraphQL and REST addresses of the project, a way to call them, and whether a key exists to do it with.
export function ConnectApiCard({ projectId }: { readonly projectId: string }) {
  const { apiUrl, isLoading } = useApiUrl();
  const keys = useSdkKeys(projectId);
  const tables = useTables(projectId);
  const [snippet, setSnippet] = useState<Snippet>('curl');
  const columns = useColumns(projectId, tables.data?.[0]?.name ?? '');
  if (isLoading) return <ConnectCard title="API: GraphQL and REST"><span className="h-24 animate-pulse rounded-md bg-bg-tertiary" /></ConnectCard>;
  const noKey = keys.data?.every((key) => key.keyType !== 'publishable') === true;
  if (!apiUrl) {
    return (
      <ConnectCard title="API: GraphQL and REST">
        <p data-testid="connect-unavailable" className="text-text-secondary">
          This installation does not report its public API address, so no address or snippet can be shown. The administrator sets it with PUBLIC_BASE_URL.
        </p>
      </ConnectCard>
    );
  }
  const urls = connectEndpoints(apiUrl, projectId);
  const table = tables.data?.[0]?.name;
  const schema = tables.data?.[0]?.schema;
  const names = columns.data?.map?.((column) => column.name);
  const code = snippet === 'curl' ? curlSnippet(apiUrl, projectId, table, undefined, names, schema) : `${sdkInstall}\n\n${sdkSnippet(apiUrl, projectId, table, undefined, names, schema)}`;
  return (
    <ConnectCard title="API: GraphQL and REST" aside={noKey && <span className={WARN_BADGE}>Setup needed: no publishable key</span>}>
      <p className="text-text-tertiary">Your tables become an API the moment you allow a role to read them. Call it from a browser with a publishable key. What you allow anon to do, anyone can do, with or without a key.</p>
      <CopyRow label="GraphQL" value={urls.graphql} />
      <CopyRow label="REST" value={urls.rest} />
      <KeyState projectId={projectId} />
      {noKey && <Link to={`/project/${projectId}/onboarding`} className="text-xs text-accent-primary hover:text-accent-primary-hover">Follow the first-call checklist</Link>}
      <div role="tablist" aria-label="Snippet" className="flex gap-1 border-b border-border-primary">
        {(['curl', 'sdk'] as const).map((kind) => (
          <button key={kind} type="button" role="tab" aria-selected={snippet === kind} onClick={() => setSnippet(kind)}
            className={cn('border-b-2 px-3 py-1.5 text-xs', snippet === kind ? 'border-purple-500 text-text-primary' : 'border-transparent text-text-secondary')}>
            {kind === 'curl' ? 'curl' : 'JavaScript SDK'}
          </button>
        ))}
      </div>
      <div className="flex items-start gap-2">
        <pre className="m-0 min-w-0 flex-1 overflow-x-auto rounded-lg border border-border-secondary bg-bg-input p-3 font-mono text-xs leading-relaxed text-text-secondary">
          <code data-testid="connect-code">{code}</code>
        </pre>
        <CopyButton value={code} label="Copy snippet" />
      </div>
      <GraphqlNameHint table={table} schema={schema} />
      <Note>A table answers once its API permissions let the caller&apos;s role read it.</Note>
    </ConnectCard>
  );
}


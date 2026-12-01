import { useRouteProjectId } from '../hooks/useRouteProjectId';
import { ConnectSnippets } from '../components/ConnectSnippets';
import { PageTitle } from '../components/ui/v2/PageTitle';

/** The project's public API: the addresses a developer calls and a snippet that runs as copied. */
export function ApiInfoPage() {
  const projectId = useRouteProjectId();
  return (
    <div className="max-w-4xl space-y-4" data-testid="api-info-page">
      <div>
        <PageTitle>API</PageTitle>
        <p className="text-sm text-text-secondary">GraphQL and REST are generated from your database schema.</p>
      </div>
      <div className="rounded-lg border border-border-primary bg-surface-card p-4">
        <ConnectSnippets projectId={projectId} />
      </div>
    </div>
  );
}

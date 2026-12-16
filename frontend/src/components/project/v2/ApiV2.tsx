import { Link } from 'react-router-dom';
import { ConnectSnippets } from '../../ConnectSnippets';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { PageSection, ProjectPage } from './ProjectPage';

// The project's public API: the addresses a developer calls and a snippet that runs as copied.
export function ApiV2() {
  const projectId = useRouteProjectId();
  return (
    <ProjectPage testId="api-info-page" title="API" description="GraphQL and REST are generated from your database schema.">
      <PageSection id="api-connect" title="Call the API">
        <ConnectSnippets projectId={projectId} />
        <p className="text-xs text-text-secondary">
          The snippets exchange a key for a session. Make one on the <Link to={`/project/${projectId}/api-keys`} className="text-accent-primary-hover underline">API keys</Link> page.
        </p>
      </PageSection>
    </ProjectPage>
  );
}

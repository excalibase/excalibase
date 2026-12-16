import { Link } from 'react-router-dom';
import { useSharedVariables } from '../../../../api/sharedVariables';
import { Section } from '../sections';

// The names the project defines once for every service. Their values are managed on the project's Variables page.
export function SharedVariablesCard({ projectId }: { readonly projectId: string }) {
  const { data, isLoading, error } = useSharedVariables(projectId);
  return (
    <Section id="app-shared-variables" title="Shared variables" aside={<Link to={`/project/${projectId}/variables`} className="text-[13px]">Manage in project →</Link>}>
      <p className="text-xs text-text-tertiary">Defined once for the whole project. An app takes one by writing <code>{'${{ shared.NAME }}'}</code> in a variable.</p>
      {isLoading && <p className="text-xs text-text-tertiary">Loading…</p>}
      {error != null && <p role="alert" className="text-xs text-bad-text">The shared variables could not be read.</p>}
      {data && data.variables.length === 0 && <p className="text-sm text-text-secondary">No shared variables yet.</p>}
      {data && data.variables.length > 0 && (
        <ul className="flex flex-wrap gap-2">
          {data.variables.map((v) => <li key={v.name} className="rounded-md border border-border-secondary bg-bg-tertiary px-2 py-1 text-xs"><code>{v.name}</code></li>)}
        </ul>
      )}
    </Section>
  );
}

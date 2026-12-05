import type { ImpactStatus } from '../../api/apiImpact';
import type { SqlFinding } from '../../types/schema';

interface Props {
  readonly status: ImpactStatus;
  readonly advice: SqlFinding[];
}

// A server that names a field twice still lists it once.
const once = (items: string[]) => [...new Set(items)];

function FindingView({ finding }: { readonly finding: SqlFinding }) {
  return (
    <li className="text-xs text-text-secondary" data-testid="api-impact-finding">
      <p>{finding.message}</p>
      {!!finding.graphql?.length && (
        <ul className="mt-1 font-mono text-text-primary" aria-label="GraphQL fields">
          {once(finding.graphql).map((field) => <li key={`g-${field}`} className="break-all">{field}</li>)}
        </ul>
      )}
      {!!finding.rest?.length && (
        <ul className="mt-1 font-mono text-text-primary" aria-label="REST endpoints">
          {once(finding.rest).map((endpoint) => <li key={`r-${endpoint}`} className="break-all">{endpoint}</li>)}
        </ul>
      )}
    </li>
  );
}

const HEADLINE: Record<Exclude<ImpactStatus, 'checking'>, { text: string; tone: string }> = {
  breaking: { text: 'This will break your API.', tone: 'text-red-400' },
  unchecked: { text: "We couldn't check what this breaks for your API. It may break GraphQL fields or REST endpoints.", tone: 'text-amber-400' },
  safe: { text: 'No GraphQL field or REST endpoint breaks.', tone: 'text-text-secondary' },
};

// ApiImpactPanel says what a schema change breaks for API clients, in plain words. A safe version is not
// offered: the API check names what breaks, not a rewrite that avoids it.
export function ApiImpactPanel({ status, advice }: Props) {
  // One live region that stays mounted, so each answer it gets is announced.
  return (
    <output className="block" aria-live="polite">
      <PanelContent status={status} advice={advice} />
    </output>
  );
}

function PanelContent({ status, advice }: Props) {
  if (status === 'checking') {
    return <span className="block text-xs text-text-tertiary">Checking what this breaks for your API...</span>;
  }
  const headline = HEADLINE[status];
  return (
    <span className="block space-y-2" data-testid="api-impact">
      <span className={`block text-sm font-medium ${headline.tone}`}>{headline.text}</span>
      {advice.length > 0 && (
        <ul className="max-h-60 space-y-2 overflow-y-auto" data-testid="api-impact-advice">
          {advice.map((finding) => <FindingView key={`${finding.code}:${finding.statement}:${finding.message}`} finding={finding} />)}
        </ul>
      )}
    </span>
  );
}

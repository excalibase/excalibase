import type { ImpactStatus } from '../../api/apiImpact';
import type { SqlFinding } from '../../types/schema';

interface Props {
  readonly status: ImpactStatus;
  readonly advice: SqlFinding[];
}

function FindingView({ finding }: { readonly finding: SqlFinding }) {
  return (
    <li className="text-xs text-text-secondary" data-testid="api-impact-finding">
      <p>{finding.message}</p>
      {!!finding.graphql?.length && (
        <ul className="mt-1 font-mono text-text-primary" aria-label="GraphQL fields">
          {finding.graphql.map((field) => <li key={`g-${field}`}>{field}</li>)}
        </ul>
      )}
      {!!finding.rest?.length && (
        <ul className="mt-1 font-mono text-text-primary" aria-label="REST endpoints">
          {finding.rest.map((endpoint) => <li key={`r-${endpoint}`}>{endpoint}</li>)}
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
  if (status === 'checking') {
    return <output className="block text-xs text-text-tertiary">Checking what this breaks for your API...</output>;
  }
  const headline = HEADLINE[status];
  return (
    <div className="space-y-2" data-testid="api-impact">
      <p className={`text-sm font-medium ${headline.tone}`}>{headline.text}</p>
      {advice.length > 0 && <ul className="space-y-2">{advice.map((finding) => <FindingView key={`${finding.code}:${finding.statement}:${finding.message}`} finding={finding} />)}</ul>}
    </div>
  );
}

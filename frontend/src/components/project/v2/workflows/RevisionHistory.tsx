import { useState } from 'react';
import { useRevisions } from '../../../../api/workflows';
import { formatInstant } from '../../../../utils/instant';
import { serverErrorMessage } from '../../../../utils/serverError';
import { Alert } from '../../../ui/v2/PageParts';
import { PageSection } from '../ProjectPage';
import { lineDiff } from './lineDiff';

const TONE = { '-': 'text-bad-text', '+': 'text-ok-text', ' ': 'text-text-tertiary' } as const;

interface Props {
  readonly projectId: string;
  readonly workflowId: string;
  readonly current: number;
  readonly source: string;
}

// Every saved revision, each comparable with the current one.
export function RevisionHistory({ projectId, workflowId, current, source }: Props) {
  const revisions = useRevisions(projectId, workflowId);
  const [chosen, setChosen] = useState<number | null>(null);
  const compared = revisions.data?.find((r) => r.revision === chosen);
  return (
    <PageSection id="workflow-revisions" title="Revisions">
      {revisions.isError && <Alert>{serverErrorMessage(revisions.error, 'The revisions could not be read')}</Alert>}
      <ul className="space-y-1.5">
        {(revisions.data ?? []).map((r) => (
          <li key={r.revision} className="flex flex-wrap items-center justify-between gap-2 text-[13px]">
            <span className="text-text-primary">Revision {r.revision}{r.revision === current ? ' (current)' : ''}
              <span className="ml-2 text-text-tertiary">{formatInstant(r.createdAt)} by {r.createdBy}</span></span>
            {r.revision !== current && (
              <button type="button" className="ghost" aria-pressed={chosen === r.revision} aria-label={`Compare revision ${r.revision}`}
                onClick={() => setChosen(chosen === r.revision ? null : r.revision)}>Compare</button>
            )}
          </li>
        ))}
      </ul>
      {compared && (
        <pre data-testid="workflow-diff" aria-label={`Changes from revision ${compared.revision} to ${current}`} className="overflow-x-auto rounded-md border border-border-primary p-3 text-xs">
          {lineDiff(compared.source, source).map((line, index) => (
            // eslint-disable-next-line react/no-array-index-key
            <div key={index} className={TONE[line.mark]}>{`${line.mark} ${line.mark === ' ' ? line.text : line.text.trimStart()}`}</div>
          ))}
        </pre>
      )}
    </PageSection>
  );
}

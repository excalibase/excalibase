import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useInvokeEdgeFunction } from '../../../../hooks/useEdgeFunctions';
import type { EdgeFunction } from '../../../../types/edgefn';
import { functionAnswer } from '../../../../utils/edgeFunctions';
import { serverErrorMessage } from '../../../../utils/serverError';
import { CopyRow } from '../connect/CopyRow';
import { Section } from '../sections';

interface Props {
  readonly projectId: string;
  readonly fn: EdgeFunction;
  readonly invokeBase: string | undefined;
  readonly canDevelop: boolean;
  readonly onDelete: (id: string) => void;
}

interface Outcome {
  readonly text: string;
  readonly ms: number;
}

// The selected function: where to call it, a test call, and its answer. The answer belongs to this function only.
export function FunctionDetail({ projectId, fn, invokeBase, canDevelop, onDelete }: Props) {
  const invoke = useInvokeEdgeFunction(projectId);
  const [body, setBody] = useState('{ }');
  const [outcome, setOutcome] = useState<Outcome | null>(null);
  const run = () => {
    const started = performance.now();
    const done = (text: string) => setOutcome({ text, ms: Math.round(performance.now() - started) });
    invoke.mutate({ fnId: fn.id, body }, {
      onSuccess: (data) => done(typeof data === 'string' ? data : JSON.stringify(data, null, 2)),
      onError: (err) => done(functionAnswer(err) ?? `Error: ${serverErrorMessage(err, 'The function did not answer')}`),
    });
  };
  const remove = canDevelop && <button type="button" className="text-bad-text hover:underline" onClick={() => onDelete(fn.id)} aria-label="Delete function">Delete</button>;
  if (fn.broken) {
    return (
      <Section id="fn-detail" title={fn.name} aside={remove}>
        <p className="text-[13px] text-bad-text">This function&apos;s stored record cannot be read, so it does not run. Delete it, or deploy it again with its code.</p>
        {canDevelop && <Link to={`/project/${projectId}/edge-functions`} className="btn">Deploy it again</Link>}
      </Section>
    );
  }
  return (
    <Section id="fn-detail" title={fn.name} aside={remove}>
      {invokeBase
        ? <CopyRow label="Invoke URL" value={`${invokeBase}/${fn.id}`} />
        : <p className="text-xs text-text-secondary">This installation does not report its public API address, so no invoke URL can be shown.</p>}
      <p className="text-xs text-text-tertiary">Calls need a key from this project. Keys are listed under <Link to={`/project/${projectId}/api-keys`}>API keys</Link>.</p>
      {canDevelop && (
        <>
          <label className="flex flex-col gap-1 text-xs text-text-tertiary">Test request body
            <textarea rows={3} spellCheck={false} value={body} onChange={(e) => setBody(e.target.value)} className="inp w-full py-2 font-mono text-xs" />
          </label>
          <div className="flex flex-wrap items-center gap-3">
            <button type="button" className="btn" disabled={invoke.isPending} onClick={run}>Invoke</button>
            {outcome === null && <span className="text-xs text-text-tertiary">Result and time appear below.</span>}
            {outcome !== null && <span className="text-xs text-text-tertiary">Took {outcome.ms} ms</span>}
          </div>
          {outcome !== null && <pre data-testid="invoke-result" className="max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-border-primary bg-bg-input p-3 font-mono text-xs text-text-primary">{outcome.text}</pre>}
        </>
      )}
    </Section>
  );
}

import { useEdgeFunctionLogs, useEdgeSecrets } from '../../../../hooks/useEdgeFunctions';
import { formatInstant } from '../../../../utils/instant';
import { serverErrorMessage } from '../../../../utils/serverError';
import { Section } from '../sections';

const SHOWN = 3;
const LEVEL: Readonly<Record<string, string>> = { error: 'text-bad-text', warn: 'text-warn-text' };

// The last few console lines of the selected function, with the way to all of them.
export function RecentLogs({ projectId, fnId, onOpen }: { readonly projectId: string; readonly fnId: string; readonly onOpen: () => void }) {
  const { data: logs = [], error } = useEdgeFunctionLogs(projectId, fnId);
  const last = logs.slice(-SHOWN);
  return (
    <Section id="fn-recent-logs" title="Recent logs" aside={<button type="button" className="text-[13px] text-accent-primary-hover hover:underline" onClick={onOpen}>Open Logs →</button>}>
      {error != null && <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(error, 'The logs could not be read')}</p>}
      {error == null && last.length === 0 && <p className="text-xs text-text-tertiary">No logs yet. Invoke the function to generate output.</p>}
      {last.map((entry) => (
        <div key={`${entry.ts}-${entry.msg}`} className="flex gap-2 font-mono text-xs">
          <span className="shrink-0 text-text-tertiary">{formatInstant(entry.ts, 'time')}</span>
          <span className={`w-10 shrink-0 uppercase ${LEVEL[entry.level] ?? 'text-text-secondary'}`}>{entry.level}</span>
          <span className="whitespace-pre-wrap break-words text-text-primary">{entry.msg}</span>
        </div>
      ))}
    </Section>
  );
}

// The names of the project's secrets; the values are never read back.
export function SecretsSummary({ projectId, onAdd }: { readonly projectId: string; readonly onAdd: () => void }) {
  const { data: secrets = [], error } = useEdgeSecrets(projectId);
  return (
    <Section id="fn-secrets-summary" title="Secrets" aside={<button type="button" className="btn" onClick={onAdd}>Add secret</button>}>
      <p className="text-xs text-text-tertiary">Secrets are available to every function in this project. Values are hidden after you save them.</p>
      {error != null && <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(error, 'The secrets could not be read')}</p>}
      <ul className="flex flex-wrap gap-2">
        {secrets.map((secret) => <li key={secret.key} className="rounded-md border border-border-secondary bg-bg-tertiary px-2 py-1 text-xs"><code>{secret.key}</code> · ••••••••</li>)}
      </ul>
    </Section>
  );
}

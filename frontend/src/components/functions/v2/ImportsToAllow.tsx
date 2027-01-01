import { useFunctionEgress } from '../../../api/functionEgress';
import { importsToAllow } from '../../../utils/functionImports';

// Said while the code is written: these imports come from hosts the project's functions may not reach, so a
// deploy would be refused. The link opens beside the page, which holds code that is not saved anywhere.
export function ImportsToAllow({ projectId, imports }: { readonly projectId: string; readonly imports: readonly string[] }) {
  const egress = useFunctionEgress(projectId);
  const blocked = importsToAllow(imports, egress.data);
  if (blocked.length === 0) return null;
  const hosts = [...new Set(blocked.map((b) => b.host))];
  return (
    <p role="status" data-testid="imports-to-allow" className="break-words rounded-lg border border-warn-border bg-warn-surface px-3 py-2 text-xs text-warn-text">
      Before you deploy, allow {hosts.join(' and ')}: this code imports {blocked.map((b) => b.spec).join(', ')} from there, and the project&apos;s functions may not reach it yet.{' '}
      <a href={`/project/${projectId}?service=functions&tab=secrets`} target="_blank" rel="noreferrer" className="underline">Open Outbound hosts in a new tab</a>
      {' '}or put the code in the function&apos;s own files.
    </p>
  );
}

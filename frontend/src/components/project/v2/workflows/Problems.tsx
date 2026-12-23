import type { Problem } from '../../../../api/workflows';

const where = (p: Problem) => [p.line ? `Line ${p.line}` : '', p.path].filter(Boolean).join(', ');

// What the server refused in a definition, each with its line where it has one.
export function Problems({ problems }: { readonly problems: readonly Problem[] }) {
  return (
    <ul role="alert" data-testid="workflow-problems" className="space-y-1 rounded-lg border border-bad-border bg-bad-surface px-4 py-3 text-sm text-bad-text">
      {problems.map((p) => (
        <li key={`${p.line}-${p.path}-${p.message}`}>{where(p) ? `${where(p)}: ${p.message}` : p.message}</li>
      ))}
    </ul>
  );
}

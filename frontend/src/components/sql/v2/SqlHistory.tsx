import { Clock, Trash2 } from 'lucide-react';

interface SqlHistoryProps {
  readonly history: readonly string[];
  readonly onPick: (query: string) => void;
  readonly onClear: () => void;
}

// The queries that ran before, in the Data tab's SQL view; opened from the History button.
export function SqlHistory({ history, onPick, onClear }: SqlHistoryProps) {
  if (history.length === 0) return <p className="border-b border-border-primary px-3.5 py-2 text-xs text-text-tertiary">Queries you run appear here.</p>;
  return (
    <ul aria-label="History" className="max-h-48 overflow-y-auto border-b border-border-primary px-2 py-1">
      {history.map((query) => (
        <li key={query}>
          <button type="button" aria-label={query} onClick={() => onPick(query)} className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left font-mono text-xs text-text-secondary hover:bg-surface-hover hover:text-text-primary">
            <Clock className="h-3.5 w-3.5 shrink-0 text-text-tertiary" aria-hidden="true" /><span className="truncate">{query}</span>
          </button>
        </li>
      ))}
      <li>
        <button type="button" onClick={onClear} className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-xs text-bad-text hover:bg-surface-hover">
          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> Clear history
        </button>
      </li>
    </ul>
  );
}

import { useCallback, useEffect, useState, type ReactNode, type TextareaHTMLAttributes } from 'react';
import { TabStrip } from '../ui/v2/TabStrip';
import { PendingInput } from './pendingInput';

export type Parsed<T> = { readonly ok: true; readonly value: T } | { readonly ok: false; readonly error: string };

const TABS = [{ key: 'visual', label: 'Visual' }, { key: 'json', label: 'JSON' }] as const;
const AREA = 'w-full rounded-lg border border-border-secondary bg-bg-input p-2.5 font-mono text-xs leading-relaxed text-text-primary';

const pretty = (value: unknown) => JSON.stringify(value, null, 2);

interface Props<T> {
  readonly label: string;
  readonly text: string;
  readonly onTextChange: (text: string) => void;
  // Reads the text as something the Visual tab can show without losing any of it.
  readonly parse: (text: string) => Parsed<T>;
  readonly renderVisual: (value: T, onChange: (next: T) => void) => ReactNode;
  // What the Visual tab writes; two-space JSON unless the value says otherwise.
  readonly format?: (value: T) => string;
  // What the JSON field needs to be tied to its form: an id, a description, whether it is in error.
  readonly areaProps?: TextareaHTMLAttributes<HTMLTextAreaElement>;
  // Told while the Visual tab holds typed text that is not in the policy, so the form can refuse to save.
  readonly onPendingChange?: (pending: boolean) => void;
}

// One policy on two tabs. The text is the only thing held: the Visual tab reads it and writes it back, so an edit on
// either shows on the other. Text the Visual tab cannot show keeps the person on JSON, with the reason.
export function VisualJsonEditor<T>({ label, text, onTextChange, parse, renderVisual, format = pretty, areaProps, onPendingChange }: Props<T>) {
  const [wanted, setWanted] = useState<string>(() => (parse(text).ok ? 'visual' : 'json'));
  const [refusal, setRefusal] = useState<string | null>(null);
  const [pendingIds, setPendingIds] = useState<ReadonlySet<string>>(new Set());
  const report = useCallback((id: string, pending: boolean) => setPendingIds((ids) => {
    if (ids.has(id) === pending) return ids;
    const next = new Set(ids);
    if (pending) next.add(id);
    else next.delete(id);
    return next;
  }), []);
  const pending = pendingIds.size > 0;
  useEffect(() => onPendingChange?.(pending), [onPendingChange, pending]);
  const parsed = parse(text);
  const active = wanted === 'visual' && parsed.ok ? 'visual' : 'json';

  const select = (key: string) => {
    if (key === 'json' && pending) return;
    if (key === 'visual' && !parsed.ok) {
      setRefusal(parsed.error);
      return;
    }
    setRefusal(null);
    setWanted(key);
  };
  const edit = (next: string) => {
    setRefusal(null);
    onTextChange(next);
  };

  return (
    <div className="space-y-3">
      <TabStrip label={`${label} view`} tabs={TABS} active={active} onSelect={select} />
      {refusal && <p role="alert" className="text-bad-text">{refusal}</p>}
      {pending && <output className="block text-xs text-bad-text">Some typed text is not in the policy yet. Add or finish it, or clear it, before you save or switch tabs.</output>}
      {active === 'visual' && parsed.ok
        ? <PendingInput.Provider value={report}>{renderVisual(parsed.value, (next) => edit(format(next)))}</PendingInput.Provider>
        : <textarea {...areaProps} aria-label={label} value={text} onChange={(e) => edit(e.target.value)} rows={14} spellCheck={false} className={AREA} />}
    </div>
  );
}

import { useState, type ReactNode } from 'react';
import { TabStrip } from '../ui/v2/TabStrip';

export type Parsed<T> = { readonly ok: true; readonly value: T } | { readonly ok: false; readonly error: string };

const TABS = [{ key: 'visual', label: 'Visual' }, { key: 'json', label: 'JSON' }] as const;
const AREA = 'w-full rounded-lg border border-border-secondary bg-bg-input p-2.5 font-mono text-xs leading-relaxed text-text-primary';

interface Props<T> {
  readonly label: string;
  readonly text: string;
  readonly onTextChange: (text: string) => void;
  // Reads the text as something the Visual tab can show without losing any of it.
  readonly parse: (text: string) => Parsed<T>;
  readonly renderVisual: (value: T, onChange: (next: T) => void) => ReactNode;
}

// One policy on two tabs. The text is the only thing held: the Visual tab reads it and writes it back, so an edit on
// either shows on the other. Text the Visual tab cannot show keeps the person on JSON, with the reason.
export function VisualJsonEditor<T>({ label, text, onTextChange, parse, renderVisual }: Props<T>) {
  const [wanted, setWanted] = useState<string>(() => (parse(text).ok ? 'visual' : 'json'));
  const [refusal, setRefusal] = useState<string | null>(null);
  const parsed = parse(text);
  const active = wanted === 'visual' && parsed.ok ? 'visual' : 'json';

  const select = (key: string) => {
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
      {active === 'visual' && parsed.ok
        ? renderVisual(parsed.value, (next) => edit(JSON.stringify(next, null, 2)))
        : <textarea aria-label={label} value={text} onChange={(e) => edit(e.target.value)} rows={14} spellCheck={false} className={AREA} />}
    </div>
  );
}

import { useState } from 'react';

// A value in a dark box with its Copy button. A failed copy says so instead of pretending.
export function CopyButton({ value, label, disabledReason }: { readonly value: string; readonly label: string; readonly disabledReason?: string }) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle');
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setState('copied');
    } catch {
      setState('failed');
    }
    setTimeout(() => setState('idle'), 1500);
  };
  return (
    <button type="button" className="btn shrink-0" aria-label={label} disabled={disabledReason !== undefined} title={disabledReason} onClick={copy}>
      {{ idle: 'Copy', copied: 'Copied', failed: 'Copy failed' }[state]}
    </button>
  );
}

export function CopyRow({ label, value }: { readonly label: string; readonly value: string }) {
  return (
    <div className="flex items-center gap-2 max-md:flex-wrap">
      <span className="w-28 shrink-0 text-text-tertiary max-md:w-full">{label}</span>
      <code className="min-w-0 flex-1 overflow-x-auto whitespace-nowrap max-md:whitespace-normal max-md:break-all rounded-md border border-border-secondary bg-bg-input px-2 py-1.5">{value}</code>
      <CopyButton value={value} label={`Copy ${label}`} />
    </div>
  );
}

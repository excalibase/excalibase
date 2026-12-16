import { useState } from 'react';
import type { SetupStep } from '../../../utils/mcpConfig';

function CopyCode({ code }: { readonly code: string }) {
  const [state, setState] = useState<'idle' | 'done' | 'failed'>('idle');
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      setState('done');
    } catch {
      setState('failed');
    }
  };
  return (
    <div className="flex items-start gap-2">
      <pre className="min-w-0 flex-1 overflow-x-auto whitespace-pre-wrap break-all rounded-lg border border-border-secondary bg-bg-input p-3 text-xs">{code}</pre>
      <div className="flex flex-col items-end gap-1">
        <button type="button" className="btn" aria-label="Copy" onClick={() => { void copy(); }}>Copy</button>
        {state === 'done' && <span role="status" className="text-xs text-text-secondary">Copied</span>}
        {state === 'failed' && <span role="status" className="text-xs text-bad-text">Copy by hand</span>}
      </div>
    </div>
  );
}

// The token's setup, shown once. Not a dialog: only "I have saved it" ends it.
export function AiSetupSteps({ steps, name, onDone }: { readonly steps: readonly SetupStep[]; readonly name: string; readonly onDone: () => void }) {
  return (
    <section aria-label="Just created" data-testid="mcp-setup" className="space-y-4 rounded-lg border border-ok-border bg-ok-surface p-4 text-[13px]">
      <p className="font-semibold text-ok-text">The token <b>{name}</b> is shown once. Copy the first step now.</p>
      {steps.map((step) => (
        <div key={step.label} className="space-y-1.5">
          <p className="text-text-secondary">{step.label}{step.file && <> in <code className="text-text-primary">{step.file}</code></>}</p>
          <CopyCode code={step.code} />
        </div>
      ))}
      <button type="button" className="pri" onClick={onDone}>I have saved it</button>
    </section>
  );
}

import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import { Button } from '../../../Button';
import { isStepUpCode, StepUpField } from './StepUpField';

interface BulkConfirmDialogProps {
  readonly count: number;
  readonly amountText: string;
  readonly campaign: string;
  readonly busy: boolean;
  readonly error?: string;
  readonly onConfirm: (stepUpCode: string) => void;
  readonly onCancel: () => void;
}

// Granting to many orgs cannot be taken back, so the admin types how many orgs it reaches, then shows the current two-step code.
export function BulkConfirmDialog({ count, amountText, campaign, busy, error, onConfirm, onCancel }: BulkConfirmDialogProps) {
  const [typed, setTyped] = useState('');
  const [code, setCode] = useState('');
  const inputId = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const ready = typed === String(count) && isStepUpCode(code) && !busy;
  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
    return () => element?.close();
  }, []);
  const cancel = (event: SyntheticEvent) => {
    event.preventDefault();
    if (!busy) onCancel();
  };
  return (
    <dialog ref={dialog} onCancel={cancel} aria-label="Confirm bulk grant" className="w-full max-w-md space-y-4 rounded-xl border border-border-primary bg-surface-card p-6 text-text-primary backdrop:bg-black/50">
      <h3 className="text-lg font-semibold">Grant {amountText} to {count.toLocaleString('en-US')} organizations?</h3>
      <p className="text-sm text-text-secondary">
        Campaign <span className="font-mono text-text-primary">{campaign}</span>. Each organization is granted once. Where the owner has not accepted the credit terms yet, the credit waits and lands when they accept.
      </p>
      <label htmlFor={inputId} className="block text-sm text-text-secondary">
        Type <span className="font-mono text-text-primary">{count}</span> to confirm{' '}
        <input id={inputId} type="text" inputMode="numeric" autoComplete="off" autoFocus value={typed} onChange={(event) => setTyped(event.target.value)}
          className="mt-1 w-full rounded-lg border border-border-primary bg-bg-secondary p-2 font-mono text-text-primary" />
      </label>
      <StepUpField value={code} onChange={setCode} />
      {error && <p role="alert" className="text-sm text-bad-text">{error}</p>}
      <div className="flex justify-end gap-2">
        <Button variant="secondary" onClick={onCancel} disabled={busy}>Cancel</Button>
        <Button variant="primary" onClick={() => onConfirm(code)} disabled={!ready}>{busy ? 'Granting…' : 'Grant credit'}</Button>
      </div>
    </dialog>
  );
}

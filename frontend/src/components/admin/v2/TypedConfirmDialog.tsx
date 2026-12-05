import { useId, useState } from 'react';
import { Button } from '../../Button';

interface TypedConfirmDialogProps {
  readonly title: string;
  readonly description: string;
  // The exact text that must be typed before the action can be confirmed.
  readonly word: string;
  readonly confirmLabel: string;
  readonly busy?: boolean;
  readonly danger?: boolean;
  readonly onConfirm: () => void;
  readonly onCancel: () => void;
}

// An action that is hard to undo asks for a word to be typed, so a stray click cannot start it.
export function TypedConfirmDialog({ title, description, word, confirmLabel, busy, danger, onConfirm, onCancel }: TypedConfirmDialogProps) {
  const [typed, setTyped] = useState('');
  const inputId = useId();
  const ready = typed === word && !busy;
  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <dialog open aria-modal="true" aria-label={title} className="static m-0 block w-full max-w-md space-y-4 rounded-xl border border-border-primary bg-surface-card p-6 text-text-primary">
        <h3 className="text-lg font-semibold">{title}</h3>
        <p className="text-sm text-text-secondary">{description}</p>
        <label htmlFor={inputId} className="block text-sm text-text-secondary">
          Type <span className="font-mono text-text-primary">{word}</span> to confirm
          <input
            id={inputId}
            type="text"
            autoComplete="off"
            className="mt-1 w-full rounded-lg border border-border-primary bg-bg-secondary p-2 font-mono text-text-primary"
            value={typed}
            onChange={(event) => setTyped(event.target.value)}
          />
        </label>
        <div className="flex justify-end gap-2">
          <Button variant="secondary" onClick={onCancel} disabled={busy}>Cancel</Button>
          <Button variant={danger ? 'danger' : 'primary'} onClick={onConfirm} disabled={!ready}>{confirmLabel}</Button>
        </div>
      </dialog>
    </div>
  );
}

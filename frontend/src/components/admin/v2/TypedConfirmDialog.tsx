import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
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
  const dialog = useRef<HTMLDialogElement>(null);
  const ready = typed === word && !busy;
  // showModal puts the dialog in the browser's top layer: focus moves in, the page behind is inert, Escape asks to close.
  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
    return () => element?.close();
  }, []);
  // Escape is the browser's cancel event. React stays in charge of closing, and a running request cannot be walked away from.
  const cancel = (event: SyntheticEvent) => {
    event.preventDefault();
    if (!busy) onCancel();
  };
  // A browser lets a page block Escape's cancel only once per user interaction: the next Escape closes the dialog
  // itself. While busy it is opened again, otherwise it is the user leaving. A close event that arrives while the
  // dialog is open again is a late one from an earlier close (StrictMode closes and reopens it), and means nothing.
  const closed = () => {
    const element = dialog.current;
    if (!element || element.open) return;
    if (busy) element.showModal();
    else onCancel();
  };
  return (
    <dialog ref={dialog} onCancel={cancel} onClose={closed} aria-label={title} className="w-full max-w-md space-y-4 rounded-xl border border-border-primary bg-surface-card p-6 text-text-primary backdrop:bg-black/50">
      <h3 className="text-lg font-semibold">{title}</h3>
      <p className="text-sm text-text-secondary">{description}</p>
      <label htmlFor={inputId} className="block text-sm text-text-secondary">
        Type <span className="font-mono text-text-primary">{word}</span> to confirm{' '}
        <input
          id={inputId}
          type="text"
          autoComplete="off"
          autoFocus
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
  );
}

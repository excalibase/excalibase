import { useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { AlertTriangle, X } from 'lucide-react';

interface ConfirmModalProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly onConfirm: () => void | Promise<unknown>;
  readonly title: string;
  readonly message: string;
  readonly confirmLabel?: string;
  readonly confirmText?: string; // If set, user must type this to confirm (destructive)
  readonly destructive?: boolean;
  readonly loading?: boolean;
  // Held back from confirming for a reason the caller shows in children.
  readonly confirmDisabled?: boolean;
  // Opens with the focus on Cancel and gives it back on close, for a question a key press can raise.
  readonly focusCancel?: boolean;
  readonly children?: ReactNode;
}

export function ConfirmModal({
  open,
  onClose,
  onConfirm,
  title,
  message,
  confirmLabel = 'Confirm',
  confirmText,
  destructive = false,
  loading = false,
  confirmDisabled = false,
  focusCancel = false,
  children,
}: ConfirmModalProps) {
  const [typed, setTyped] = useState('');
  // One confirm per opening: cleared when a returned promise settles, when the
  // caller's loading state ends, or when the dialog closes.
  const [submitted, setSubmitted] = useState(false);
  const submittedRef = useRef(false);
  const wasLoading = useRef(loading);

  const release = () => {
    submittedRef.current = false;
    setSubmitted(false);
  };

  useEffect(() => {
    if (wasLoading.current && !loading) release();
    wasLoading.current = loading;
  }, [loading]);

  useEffect(() => {
    if (!open) release();
  }, [open]);

  const cancelRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!open || !focusCancel) return undefined;
    const before = document.activeElement as HTMLElement | null;
    cancelRef.current?.focus();
    return () => before?.focus();
  }, [open, focusCancel]);

  const titleId = useId();
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  useEffect(() => {
    if (!open) return undefined;
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setTyped('');
        onCloseRef.current();
      }
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [open]);

  if (!open) return null;

  const canConfirm = !confirmDisabled && (confirmText ? typed === confirmText : true);

  const handleConfirm = () => {
    if (!canConfirm || loading || submittedRef.current) return;
    submittedRef.current = true;
    setSubmitted(true);
    const result = onConfirm();
    setTyped('');
    if (result instanceof Promise) void result.finally(release);
  };

  const handleClose = () => {
    setTyped('');
    onClose();
  };

  return (
    <>
      <button
        type="button"
        className="fixed inset-0 bg-black/50 z-50 cursor-default border-0 p-0"
        onClick={handleClose}
        aria-label="Close dialog"
        data-testid="modal-backdrop"
      />
      <div className="fixed inset-0 z-50 flex items-center justify-center p-4 pointer-events-none" data-testid="confirm-modal">
        <div
          role="dialog"
          aria-modal="true"
          aria-labelledby={titleId}
          className="flex max-h-full flex-col bg-surface-card border border-border-primary rounded-xl shadow-2xl w-full max-w-md pointer-events-auto"
        >
          {/* Header */}
          <div className="flex items-center gap-3 px-6 pt-5 pb-0">
            {destructive && (
              <div className="p-2 rounded-full bg-red-500/10">
                <AlertTriangle className="w-5 h-5 text-red-400" />
              </div>
            )}
            <h3 id={titleId} className="text-lg font-semibold text-text-primary flex-1">{title}</h3>
            <button
              onClick={handleClose}
              aria-label="Close"
              className="p-1 rounded-lg text-text-tertiary hover:text-text-primary hover:bg-surface-hover"
              data-testid="modal-close"
            >
              <X className="w-5 h-5" />
            </button>
          </div>

          {/* Body */}
          <div className="min-h-0 overflow-y-auto px-6 py-4">
            <p className="text-sm text-text-secondary">{message}</p>
            {children && <div className="mt-3">{children}</div>}
            {confirmText && (
              <div className="mt-4">
                <p className="text-xs text-text-tertiary mb-2">
                  Type <span className="font-mono font-bold text-text-primary">{confirmText}</span> to confirm
                </p>
                <input
                  type="text"
                  value={typed}
                  onChange={(e) => setTyped(e.target.value)}
                  className="w-full px-3 py-2 rounded-lg border border-border-primary bg-bg-primary text-text-primary text-sm focus:outline-none focus:ring-2 focus:ring-purple-500"
                  placeholder={confirmText}
                  aria-label={`Type ${confirmText} to confirm`}
                  data-testid="confirm-input"
                  autoFocus
                />
              </div>
            )}
          </div>

          {/* Footer */}
          <div className="flex justify-end gap-3 px-6 pb-5">
            <button
              ref={cancelRef}
              onClick={handleClose}
              className="px-4 py-2 text-sm font-medium rounded-lg text-text-secondary hover:text-text-primary hover:bg-surface-hover transition-colors"
              data-testid="modal-cancel"
            >
              Cancel
            </button>
            <button
              onClick={handleConfirm}
              disabled={!canConfirm || loading || submitted}
              className={`px-4 py-2 text-sm font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${
                destructive
                  ? 'bg-red-600 hover:bg-red-700 text-white'
                  : 'bg-purple-500 hover:bg-purple-600 text-white'
              }`}
              data-testid="modal-confirm"
            >
              {loading ? 'Processing...' : confirmLabel}
            </button>
          </div>
        </div>
      </div>
    </>
  );
}

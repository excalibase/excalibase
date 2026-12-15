import { useEffect, useRef, type ReactNode } from 'react';

interface Props {
  readonly titleId: string;
  readonly title: string;
  readonly onClose: () => void;
  readonly onBack?: () => void;
  readonly aside?: string;
  readonly children: ReactNode;
}

const FOCUSABLE = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled])';

// The modal of the Add service boards: a scrim, a titled panel, Escape closes, Tab stays inside, focus returns to where it was.
export function DialogFrame({ titleId, title, onClose, onBack, aside, children }: Props) {
  const panel = useRef<HTMLDialogElement>(null);
  const close = useRef(onClose);
  useEffect(() => {
    close.current = onClose;
  }, [onClose]);

  useEffect(() => {
    const before = document.activeElement as HTMLElement | null;
    panel.current?.querySelector<HTMLElement>('input:checked, input, button')?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') close.current();
      if (event.key !== 'Tab' || !panel.current) return;
      const items = [...panel.current.querySelectorAll<HTMLElement>(FOCUSABLE)];
      const first = items[0];
      const last = items.at(-1);
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus(); }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus(); }
    };
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      before?.focus();
    };
  }, []);

  return (
    <div className="fixed inset-0 z-40 flex items-start justify-center overflow-y-auto bg-[rgba(5,6,10,0.72)] p-4 pt-14">
      <dialog open ref={panel} aria-modal="true" aria-labelledby={titleId} className="static m-0 flex w-full p-0 text-inherit max-w-[760px] flex-col rounded-xl border border-border-secondary bg-bg-secondary">
        <div className="flex items-center gap-2 border-b border-border-primary px-5 py-4">
          {onBack && <button type="button" className="ghost" aria-label="Back to the choice" onClick={onBack}>‹</button>}
          <h2 id={titleId} className="m-0 text-lg font-semibold">{title}</h2>
          {aside && <span className="text-xs text-text-tertiary">{aside}</span>}
          <button type="button" aria-label="Close" className="ghost ml-auto h-10 w-10 justify-center" onClick={onClose}>✕</button>
        </div>
        {children}
      </dialog>
    </div>
  );
}

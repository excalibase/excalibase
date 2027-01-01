import { useEffect, useRef, type ReactNode } from 'react';
import { BetaMark } from '../../../ui/v2/BetaMark';
import type { Stage } from '../../../../utils/stage';

interface Props {
  readonly titleId: string;
  readonly title: string;
  readonly onClose: () => void;
  readonly onBack?: () => void;
  readonly aside?: string;
  readonly mark?: Stage;
  // Nothing closes it while this is set: a one-time secret is on screen.
  readonly locked?: boolean;
  // A request is in flight: nothing closes it either, but focus stays where it is.
  readonly busy?: boolean;
  readonly children: ReactNode;
}

const FOCUSABLE = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled])';

// The controls a person can reach: a step kept in the page but hidden has none.
function controls(root: HTMLElement): HTMLElement[] {
  return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter((el) => !el.closest('[hidden]'));
}

// The checked radio, else the first field, else the first button: never the close or back button of the header.
function firstFocus(root: HTMLElement | null): HTMLElement | null | undefined {
  if (!root) return null;
  const all = controls(root);
  const body = all.filter((el) => !el.closest('[data-dialog-header]'));
  return body.find((el) => el.matches('input[type=radio]:checked'))
    ?? body.find((el) => el.matches('input:not([type=radio]):not([type=checkbox]),select,textarea'))
    ?? body.find((el) => el.matches('input,button'))
    ?? all[0];
}

// The modal of the Add service boards: a scrim, a titled panel, Escape closes, Tab stays inside, focus returns to where it was.
export function DialogFrame({ titleId, title, onClose, onBack, aside, mark, locked = false, busy = false, children }: Props) {
  const panel = useRef<HTMLDialogElement>(null);
  const close = useRef(onClose);
  const hold = useRef(locked);
  useEffect(() => {
    close.current = onClose;
    hold.current = locked || busy;
  }, [onClose, locked, busy]);

  useEffect(() => {
    if (locked) firstFocus(panel.current)?.focus();
  }, [locked]);

  useEffect(() => {
    const before = document.activeElement as HTMLElement | null;
    firstFocus(panel.current)?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !hold.current) close.current();
      if (event.key !== 'Tab' || !panel.current) return;
      const items = controls(panel.current);
      const first = items[0];
      const last = items.at(-1);
      const outside = !panel.current.contains(document.activeElement);
      if (outside || (event.shiftKey && document.activeElement === first) || (!event.shiftKey && document.activeElement === last)) {
        event.preventDefault();
        (event.shiftKey ? last : first)?.focus();
      }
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
        <div data-dialog-header className="flex items-center gap-2 border-b border-border-primary px-5 py-4">
          {onBack && !locked && !busy && <button type="button" className="ghost" aria-label="Back to the choice" onClick={onBack}>‹</button>}
          <h2 id={titleId} className="m-0 text-lg font-semibold">{title}</h2>
          {mark && <BetaMark stage={mark} />}
          {aside && <span className="text-xs text-text-tertiary">{aside}</span>}
          {!locked && !busy && <button type="button" aria-label="Close" className="ghost ml-auto h-10 w-10 justify-center" onClick={onClose}>✕</button>}
        </div>
        {children}
      </dialog>
    </div>
  );
}

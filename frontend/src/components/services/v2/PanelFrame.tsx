import { useEffect, useId, useRef } from 'react';
import { X } from 'lucide-react';
import { useHeldSecret } from '../../../stores/held-secret';
import { ToneBadge } from '../../containers/ContainerBits';
import type { CardStatus } from './cardStatus';
import { PanelTabs } from './PanelTabs';
import type { PanelTab } from './panelState';
import type { Stage } from '../../../utils/stage';
import { BetaMark } from '../../ui/v2/BetaMark';

interface PanelFrameProps {
  readonly title: string;
  readonly subtitle?: React.ReactNode;
  // A sentence about the whole service, under the header and above the tabs.
  readonly note?: string;
  // Marks the service "Alpha" or "Beta" beside its name.
  readonly mark?: Stage;
  readonly status?: CardStatus;
  readonly onClose: () => void;
  // Names the tab list for assistive technology: the kind of service, e.g. "Database".
  readonly tabsLabel?: string;
  readonly tabs?: readonly PanelTab[];
  readonly tab?: string;
  readonly onTab?: (key: string) => void;
  readonly idPrefix: string;
  // The tabs drop what they show when left, so a held secret asks before a tab changes.
  readonly guardTabs?: boolean;
  // A one-time secret is on screen: Escape and the close button wait until the user is done with it.
  readonly held?: boolean;
  readonly children: React.ReactNode;
}

// Whether the panel's top edge is in the upper half of the window.
const isHighOnScreen = (element: HTMLElement): boolean => {
  const { top } = element.getBoundingClientRect();
  return top >= 0 && top < window.innerHeight / 2;
};

export function PanelCloseButton({ onClose, held = false }: { readonly onClose: () => void; readonly held?: boolean }) {
  return (
    <button type="button" aria-label="Close panel" onClick={onClose} disabled={held} title={held ? 'Copy the secret and press Done first: it is shown once' : undefined} className="rounded-lg p-1.5 text-text-tertiary hover:bg-surface-hover hover:text-text-primary">
      <X className="h-4 w-4" aria-hidden="true" />
    </button>
  );
}

// The side panel's header (name, status, close) and its tabs. A service with
// no tabs shows its one view under the header.
export function PanelFrame({ title, subtitle, note, mark, status, onClose, tabsLabel = title, tabs = [], tab = '', onTab, idPrefix, guardTabs = false, held = false, children }: PanelFrameProps) {
  const panel = useRef<HTMLElement>(null);
  const close = useRef(onClose);
  close.current = onClose;
  // Any tab of the panel holding a secret (not only this frame's own prop) keeps the panel open.
  const anyHeld = useHeldSecret((state) => state.holders.length > 0);
  const holding = useRef(held || anyHeld);
  holding.current = held || anyHeld;
  const holderId = useId();
  useEffect(() => {
    const { hold, release } = useHeldSecret.getState();
    if (held) hold(holderId);
    return () => release(holderId);
  }, [held, holderId]);
  // Opening a panel moves focus into it, and brings it into view only when it
  // sits low on the screen, as when it is stacked under the cards on a phone.
  // A panel beside the cards is already in view, and scrolling to it would
  // move a tall tab such as Connect by itself. Escape closes it when it came from
  // inside it: not from a dialog opened over it, which handles its own.
  useEffect(() => {
    const element = panel.current;
    if (!element) return undefined;
    element.focus({ preventScroll: true });
    if (!isHighOnScreen(element)) element.scrollIntoView?.({ block: 'start' });
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented && !holding.current) close.current();
    };
    element.addEventListener('keydown', onKeyDown);
    return () => element.removeEventListener('keydown', onKeyDown);
  }, []);
  return (
    <section ref={panel} tabIndex={-1} aria-label={`${title} panel`} className="min-w-0 flex-1 border-l md:overflow-y-auto border-border-primary bg-bg-secondary px-5 pb-5 pt-[18px] outline-none" data-testid="service-panel">
      <header className="mb-4 flex items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex min-w-0 items-center gap-2">
            <h2 className="truncate text-lg font-semibold text-text-primary">{title}</h2>
            {mark && <BetaMark stage={mark} />}
          </div>
          {subtitle && <p className="truncate text-xs text-text-tertiary">{subtitle}</p>}
        </div>
        <div className="flex items-center gap-2">
          {status && <ToneBadge {...status} testId="panel-status" />}
          <PanelCloseButton onClose={onClose} held={held || anyHeld} />
        </div>
      </header>
      {note && <p role="note" className="mb-4 text-xs text-text-secondary">{note}</p>}
      {tabs.length > 0 && onTab ? (
        <PanelTabs label={tabsLabel} tabs={tabs} active={tab} onSelect={onTab} idPrefix={idPrefix} guardLeave={guardTabs}>
          {children}
        </PanelTabs>
      ) : (
        children
      )}
    </section>
  );
}

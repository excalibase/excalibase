import { Fragment, useEffect, useRef, type KeyboardEvent } from 'react';
import { cn } from '../../../utils/cn';

export interface AdminTab {
  id: string;
  label: string;
  // Starts a new group of tabs: a thin separator is drawn before it.
  startsGroup?: boolean;
  // A short count or state beside the label, as in "Abuse 98".
  badge?: { text: string; tone: 'neutral' | 'bad' | 'warn' };
}

const BADGE_TONE = {
  neutral: 'text-text-secondary',
  bad: 'text-bad-text',
  warn: 'text-warn-text',
} as const;

// Up and Down walk the sidebar; Left and Right walk it where it is a row, on a narrow screen.
const ARROW_STEPS: Record<string, number> = { ArrowDown: 1, ArrowUp: -1, ArrowRight: 1, ArrowLeft: -1 };

interface AdminTabsProps {
  readonly tabs: readonly AdminTab[];
  readonly active: string;
  readonly onChange: (id: string) => void;
}

// The sections of the admin console, down the left as on the canvas. Up and Down (and Left and Right) move between them; the active one is the only one in the tab order. Narrow screens lay them out in one row that scrolls.
export function AdminTabs({ tabs, active, onChange }: AdminTabsProps) {
  const refs = useRef<Record<string, HTMLButtonElement | null>>({});
  // A long bar scrolls sideways, so the chosen tab is brought into view.
  useEffect(() => {
    refs.current[active]?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' });
  }, [active]);
  const move = (event: KeyboardEvent, index: number) => {
    const step = ARROW_STEPS[event.key];
    if (step === undefined) return;
    event.preventDefault();
    const next = tabs[(index + step + tabs.length) % tabs.length];
    onChange(next.id);
    refs.current[next.id]?.focus();
  };
  return (
    <div className="flex-shrink-0 border-b border-border-primary md:w-[200px] md:border-b-0 md:border-r md:px-2.5 md:py-4">
      <div role="tablist" aria-orientation="vertical" aria-label="Admin sections"
        className="flex flex-row flex-nowrap items-center gap-0.5 overflow-x-auto [scrollbar-width:none] md:flex-col md:items-stretch md:overflow-x-visible [&::-webkit-scrollbar]:hidden">
        {tabs.map((tab, index) => (
          <Fragment key={tab.id}>
            {tab.startsGroup && <span aria-hidden="true" data-tab-separator className="mx-2 h-5 w-px shrink-0 bg-border-primary md:mx-1 md:my-2.5 md:h-px md:w-auto" />}
            <button
              ref={(el) => { refs.current[tab.id] = el; }}
              id={`admin-tab-${tab.id}`}
              role="tab"
              type="button"
              aria-selected={tab.id === active}
              aria-controls={`admin-panel-${tab.id}`}
              tabIndex={tab.id === active ? 0 : -1}
              onClick={() => onChange(tab.id)}
              onKeyDown={(event) => move(event, index)}
              className={cn('shrink-0 rounded-md px-3 py-2 min-h-9 text-left text-[13px] whitespace-nowrap',
                tab.id === active ? 'bg-warn-surface text-text-primary' : 'text-text-secondary hover:text-text-primary')}
            >
              {tab.label}
              {tab.badge && ' '}
              {tab.badge && <span className={cn('tabular-nums', BADGE_TONE[tab.badge.tone])}>· {tab.badge.text}</span>}
            </button>
          </Fragment>
        ))}
      </div>
    </div>
  );
}

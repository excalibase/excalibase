import { useRef } from 'react';
import { cn } from '../../../utils/cn';

export interface Tab {
  readonly key: string;
  readonly label: string;
}

interface Props {
  readonly label: string;
  readonly tabs: readonly Tab[];
  readonly active: string;
  readonly onSelect: (key: string) => void;
}

// A row of page tabs with a roving focus: the active tab is the one in the tab order; arrows, Home and End move.
export function TabStrip({ label, tabs, active, onSelect }: Props) {
  const buttons = useRef<Array<HTMLButtonElement | null>>([]);
  const move = (event: React.KeyboardEvent, index: number) => {
    const last = tabs.length - 1;
    const target = { ArrowRight: index === last ? 0 : index + 1, ArrowLeft: index === 0 ? last : index - 1, Home: 0, End: last }[event.key];
    if (target === undefined) return;
    event.preventDefault();
    buttons.current[target]?.focus();
    onSelect(tabs[target].key);
  };
  return (
    <div role="tablist" aria-label={label} className="flex flex-wrap gap-1 border-b border-border-primary text-[13px]">
      {tabs.map((tab, index) => {
        const on = tab.key === active;
        return (
          <button
            key={tab.key}
            ref={(node) => { buttons.current[index] = node; }}
            type="button"
            role="tab"
            aria-selected={on}
            tabIndex={on ? 0 : -1}
            onClick={() => onSelect(tab.key)}
            onKeyDown={(event) => move(event, index)}
            className={cn('border-b-2 px-3 py-2.5', on ? 'border-purple-500 text-text-primary' : 'border-transparent text-text-secondary hover:text-text-primary')}
          >
            {tab.label}
          </button>
        );
      })}
    </div>
  );
}

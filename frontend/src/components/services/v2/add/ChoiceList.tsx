import { Box, Code2, Database, FolderOpen, Globe, type LucideIcon } from 'lucide-react';
import type { AddChoice, AddKind } from './addModel';
import { cn } from '../../../../utils/cn';
import { BetaMark } from '../../../ui/v2/BetaMark';

const ICONS: Record<AddKind, LucideIcon> = { database: Database, app: Box, site: Globe, functions: Code2, storage: FolderOpen, sibling: Database };

interface Props {
  readonly choices: readonly AddChoice[];
  readonly kind: AddKind;
  readonly onKind: (kind: AddKind) => void;
}

// One radio card per service the project can add.
export function ChoiceList({ choices, kind, onKind }: Props) {
  return (
    <div role="radiogroup" aria-label="Service" className="grid grid-cols-1 gap-2.5 px-5 py-4 text-[13px] sm:grid-cols-2">
      {choices.map(({ kind: value, label, detail, mark }) => {
        const Icon = ICONS[value];
        const on = value === kind;
        return (
          <div key={value} className={cn('relative flex items-start gap-3 rounded-[10px] p-3', on ? 'border-2 border-[#6946e6] bg-purple-50 dark:bg-[#1a1730]' : 'border border-border-secondary bg-surface-card')}>
            <input id={`add-${value}`} type="radio" name="service" value={value} checked={on} onChange={() => onKind(value)} className="relative z-10 mt-1" />
            <label htmlFor={`add-${value}`} className="flex flex-1 cursor-pointer flex-col gap-1 after:absolute after:inset-0">
              <span className="flex items-center gap-2 font-semibold"><Icon className="h-[18px] w-[18px] text-text-secondary" aria-hidden="true" />{label}{mark && <>{' '}<BetaMark stage={mark.stage} /></>}</span>
              <span className="text-text-tertiary">{detail}</span>
              {mark && <span className="text-xs text-text-secondary">{mark.note}</span>}
            </label>
          </div>
        );
      })}
    </div>
  );
}

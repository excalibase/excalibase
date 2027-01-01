import type { ReactNode } from 'react';
import { cn } from '../../utils/cn';

interface Props {
  readonly number: number;
  readonly title: string;
  readonly hint: string;
  readonly done: boolean;
  readonly current: boolean;
  readonly children?: ReactNode;
}

// One step of the checklist: a tick when done, the number when not, the next one outlined.
export function StepItem({ number, title, hint, done, current, children }: Props) {
  return (
    <li className={cn('flex items-start gap-3 rounded-[10px] border p-3', current ? 'border-[#6946e6] bg-purple-50 dark:bg-[#1a1730]' : 'border-border-primary bg-surface-card')}>
      <span aria-hidden="true" className={cn('mt-0.5 grid h-[22px] w-[22px] shrink-0 place-content-center rounded-full border text-xs', done ? 'border-ok-border bg-ok-surface text-ok-text' : 'border-border-secondary text-text-secondary')}>
        {done ? '✓' : number}
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-1 text-[13px]">
        <div className="font-semibold">{title}<span className="sr-only">{done ? ', done' : ', to do'}</span></div>
        <div className="text-text-tertiary">{hint}</div>
        {children}
      </div>
    </li>
  );
}

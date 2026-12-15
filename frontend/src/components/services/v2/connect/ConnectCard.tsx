import type { ReactNode } from 'react';

interface ConnectCardProps {
  readonly title: string;
  // Sits at the right of the title: a state badge.
  readonly aside?: ReactNode;
  readonly children: ReactNode;
}

// One section of the Connect tab: a titled card, the same on every section.
export function ConnectCard({ title, aside, children }: ConnectCardProps) {
  return (
    <section aria-label={title} className="flex flex-col gap-2.5 rounded-[10px] border border-border-primary bg-surface-card p-3.5 text-[13px]">
      <div className="flex items-center gap-2">
        <h3 className="font-semibold text-text-primary">{title}</h3>
        {aside && <span className="ml-auto">{aside}</span>}
      </div>
      {children}
    </section>
  );
}

export function Note({ children }: { readonly children: ReactNode }) {
  return <p className="text-xs text-text-tertiary">{children}</p>;
}

const BADGE = 'rounded-full border px-2 py-0.5 text-xs whitespace-nowrap';
export const WARN_BADGE = `${BADGE} border-warn-border bg-warn-surface text-warn-text`;
export const OK_BADGE = `${BADGE} border-ok-border bg-ok-surface text-ok-text`;
export const NEUTRAL_BADGE = `${BADGE} border-border-secondary text-text-secondary`;

import type { ReactNode } from 'react';
import type { OrgUsage } from './usageModel';
import type { TierConfig } from '../../api/tiers';

export function Section({ title, children }: { readonly title: string; readonly children: ReactNode }) {
  return (
    <section aria-label={title} className="space-y-3 rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px]">
      <h2 className="text-[15px] font-semibold text-text-primary">{title}</h2>
      {children}
    </section>
  );
}

// A label and its value; `large` makes the value the figure of the card (the balance).
export function Line({ label, value, large = false }: { readonly label: string; readonly value: ReactNode; readonly large?: boolean }) {
  return (
    <div className="flex items-baseline justify-between gap-3 border-b border-border-primary py-1.5 text-text-primary last:border-0">
      <span className={large ? 'text-text-secondary' : undefined}>{label}</span>
      <span className={large ? 'text-[28px] font-semibold' : 'font-medium'}>{value}</span>
    </div>
  );
}

export const gib = (value: number) => `${Number.isInteger(value) ? value : value.toFixed(1)} GiB`;

export function projectsValue(projects: OrgUsage['projects'], limitsKnown: boolean): string {
  if (projects.used === null) return '—';
  if (projects.limit !== null) return `${projects.used} of ${projects.limit}`;
  return limitsKnown ? `${projects.used} (no limit)` : String(projects.used);
}

export function appsValue(apps: number | null, tier: TierConfig | undefined): string {
  if (apps === null) return '—';
  return tier ? `${apps} of ${tier.maxApps}` : String(apps);
}

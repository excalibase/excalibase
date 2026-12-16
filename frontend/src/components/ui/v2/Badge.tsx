import type { ReactNode } from 'react';

export type BadgeTone = 'ok' | 'warn' | 'bad' | 'neutral';

const TONES: Record<BadgeTone, string> = {
  ok: 'border-ok-border bg-ok-surface text-ok-text',
  warn: 'border-warn-border bg-warn-surface text-warn-text',
  bad: 'border-bad-border bg-bad-surface text-bad-text',
  neutral: 'border-border-secondary text-text-secondary',
};

// The pill of the Design system board: a status or a plan, never the only carrier of meaning (the text says it).
export function Badge({ tone = 'neutral', children }: { readonly tone?: BadgeTone; readonly children: ReactNode }) {
  return <span className={`inline-block whitespace-nowrap rounded-full border px-2 py-0.5 text-xs ${TONES[tone]}`}>{children}</span>;
}

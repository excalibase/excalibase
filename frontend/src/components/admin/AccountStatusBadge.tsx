import { cn } from '../../utils/cn';
import type { AccountStatus } from '../../api/adminConsole';

const LOOK: Record<AccountStatus, { label: string; tone: string }> = {
  active: { label: 'Active', tone: 'bg-ok-surface text-ok-text border-ok-border' },
  suspended: { label: 'Suspended', tone: 'bg-bad-surface text-bad-text border-bad-border' },
  disabled: { label: 'Disabled', tone: 'bg-warn-surface text-warn-text border-warn-border' },
};

// The status an account's data wears everywhere in the console: a project of a
// suspended owner reads "Suspended", never the database's own "Active".
export function AccountStatusBadge({ status, className }: { readonly status: AccountStatus; readonly className?: string }) {
  const look = LOOK[status] ?? LOOK.disabled;
  return <span className={cn('inline-flex px-2.5 py-1 text-xs font-medium rounded-full border', look.tone, className)}>{look.label}</span>;
}

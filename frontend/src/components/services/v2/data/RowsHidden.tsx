import { CopyButton } from '../connect/CopyRow';
import type { RowPolicyNote } from '../../../../types/schema';

// An empty grid over a table whose row policies can hide its rows: not "no rows
// yet" (EXC-1334). SQL comes only where no policy of the owner's is in play.
export function RowsHidden({ table, note: { login, sql } }: { readonly table: string; readonly note: RowPolicyNote }) {
  return (
    <div className="flex-1 p-8 text-center text-sm text-text-secondary max-md:p-4" data-testid="rows-hidden">
      <p className="font-medium text-text-primary">No rows to show in {table}</p>
      {sql ? (
        <>
          <p className="mx-auto mt-1 max-w-xl">
            Row-level security is on, your own login owns this table and it has no policy, so Studio and the APIs can read
            none of its rows. To change that, run this over your own connection (Connect tab):
          </p>
          <div className="mx-auto mt-3 flex max-w-xl items-start gap-2 text-left max-md:flex-wrap">
            <code className="min-w-0 flex-1 break-all rounded-md border border-border-secondary bg-bg-input px-2 py-1.5 font-mono text-xs text-text-primary">{sql}</code>
            <CopyButton value={sql} label="Copy SQL" />
          </div>
          <p className="mx-auto mt-3 max-w-xl">After it, the app login ({login}), which Studio and the APIs use, will read every row.</p>
        </>
      ) : (
        <p className="mx-auto mt-1 max-w-xl">
          Row-level security is on and your own login owns this table. You have row policies on it, or on the table it is
          a partition of, so no SQL is offered here: opening this table to the app login ({login}), which Studio and the APIs
          use, could show rows those policies hide. Change the policies over your own connection (Connect tab).
        </p>
      )}
    </div>
  );
}

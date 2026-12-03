import { useState } from 'react';
import { ShieldAlert } from 'lucide-react';
import { serverErrorMessage } from '../../../utils/serverError';
import { useNetRawContainers, useRecreateNetRaw } from '../../../hooks/useAdminConsole';

// Tenant databases made before NET_RAW was dropped (EXC-683) keep it until recreated; nothing restarts one unasked.
export function NetRawBanner() {
  const { data } = useNetRawContainers();
  const recreate = useRecreateNetRaw();
  const [confirming, setConfirming] = useState<string | null>(null);
  const held = Array.isArray(data?.containers) ? data.containers : [];
  if (held.length === 0) return null;
  return (
    <div role="alert" className="border border-amber-500/50 bg-amber-500/10 rounded-lg p-3 space-y-2">
      <p className="flex items-center gap-2 text-sm font-medium">
        <ShieldAlert className="w-4 h-4" />
        {held.length} tenant {held.length === 1 ? 'container holds' : 'containers hold'} NET_RAW
      </p>
      <p className="text-xs text-text-secondary">
        A compromised one could forge another&apos;s address on the tenants network. Recreating restarts the database for a few seconds on the same data; a stopped one stays stopped. Nothing restarts unless you ask.
      </p>
      <ul className="space-y-1">
        {held.map((one) => (
          <li key={one.name} className="flex items-center justify-between gap-2 text-sm">
            <span className="font-mono text-xs truncate">{one.name} <span className="text-text-tertiary">({one.running ? 'running' : 'stopped'})</span></span>
            {confirming === one.name ? (
              <span className="flex gap-2 shrink-0">
                <button
                  type="button"
                  className="text-xs px-2 py-1 rounded bg-amber-500 text-black disabled:opacity-50"
                  disabled={recreate.isPending}
                  onClick={() => recreate.mutate(one.name, { onSettled: () => setConfirming(null) })}
                >
                  {recreate.isPending ? 'Recreating…' : `Restart ${one.name} now`}
                </button>
                <button type="button" className="text-xs px-2 py-1 rounded border border-border-primary" disabled={recreate.isPending} onClick={() => setConfirming(null)}>
                  Cancel
                </button>
              </span>
            ) : (
              <button type="button" className="text-xs px-2 py-1 rounded border border-border-primary shrink-0" disabled={recreate.isPending} onClick={() => setConfirming(one.name)}>
                Recreate
              </button>
            )}
          </li>
        ))}
      </ul>
      {recreate.isError && <output className="block text-xs text-red-400">{serverErrorMessage(recreate.error, 'The recreate failed')}</output>}
    </div>
  );
}

import { useState } from 'react';
import { Button } from '../../../Button';
import { useConsoleOrgs } from '../../../../hooks/useAdminConsole';
import { dollars } from '../../../../pages/usage/creditsFormat';
import { AdminReadFailed } from '../../AdminReadFailed';
import { GrantCreditDialog } from '../GrantCreditDialog';

const MATCHES = 8;

// Credits → Grant to one org: find the organization, then add or take back credit with a reason and a two-step code.
export function SingleGrantPanel() {
  const [search, setSearch] = useState('');
  const [chosen, setChosen] = useState<{ id: string; slug: string } | null>(null);
  const [notice, setNotice] = useState('');
  const query = useConsoleOrgs({ q: search.trim(), limit: MATCHES });
  return (
    <div className="space-y-3">
      <label className="block text-sm text-text-secondary">
        <span>Find an organization</span>
        <input className="mt-1 w-full rounded-lg bg-bg-secondary border border-border-primary p-2 text-text-primary" placeholder="name, slug or owner email"
          value={search} onChange={(event) => { setSearch(event.target.value); setNotice(''); }} />
      </label>
      {notice && <p role="status" className="text-sm text-ok-text">{notice}</p>}
      {query.isError && <AdminReadFailed what="The organizations" error={query.error} onRetry={() => void query.refetch()} />}
      {query.data && query.data.items.length === 0 && <p className="text-sm text-text-secondary">No organization matches.</p>}
      {query.data && query.data.items.length > 0 && (
        <ul className="divide-y divide-border-primary rounded-xl border border-border-primary bg-surface-card">
          {query.data.items.map((org) => (
            <li key={org.id} className="flex items-center justify-between gap-3 p-3">
              <div className="min-w-0">
                <div className="font-medium">{org.name} <span className="font-mono text-xs text-text-tertiary">{org.slug}</span></div>
                <div className="truncate text-xs text-text-tertiary">{org.ownerEmail}{org.creditMicros == null ? '' : ` · balance ${dollars(org.creditMicros)}`}</div>
              </div>
              <Button size="sm" variant="secondary" onClick={() => setChosen({ id: org.id, slug: org.slug })}>Grant credit</Button>
            </li>
          ))}
        </ul>
      )}
      {chosen && (
        <GrantCreditDialog
          orgId={chosen.id}
          orgSlug={chosen.slug}
          onDone={() => { setNotice(`Credit changed for ${chosen.slug}.`); setChosen(null); void query.refetch(); }}
          onCancel={() => setChosen(null)}
        />
      )}
    </div>
  );
}

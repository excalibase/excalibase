import { useBulkCampaigns } from '../../../../api/creditBulk';
import { dollars } from '../../../../pages/usage/creditsFormat';
import { formatInstant } from '../../../../utils/instant';
import { AdminReadFailed } from '../../AdminReadFailed';

// Every bulk grant so far, with how much has landed and how much still waits for the owner to accept the terms.
export function CampaignHistory() {
  const query = useBulkCampaigns(true);
  if (query.isError) return <AdminReadFailed what="The campaigns" error={query.error} onRetry={() => void query.refetch()} />;
  if (!query.data) return <p className="text-sm text-text-secondary">Loading campaigns…</p>;
  if (query.data.length === 0) return <p className="text-sm text-text-secondary">No campaigns yet.</p>;
  return (
    <div className="overflow-x-auto rounded-xl border border-border-primary bg-surface-card">
      <table className="w-full text-left text-sm">
        <thead className="text-xs uppercase tracking-wide text-text-tertiary">
          <tr>
            <th className="p-3">Campaign</th><th className="p-3">Each</th><th className="p-3">Orgs</th>
            <th className="p-3">Applied</th><th className="p-3">Pending</th><th className="p-3">Created</th>
          </tr>
        </thead>
        <tbody>
          {query.data.map((campaign) => (
            <tr key={campaign.campaign} className="border-t border-border-primary align-top">
              <td className="p-3"><div className="font-mono">{campaign.campaign}</div><div className="text-xs text-text-tertiary">{campaign.reason}</div></td>
              <td className="p-3 tabular-nums">{dollars(campaign.amountMicros)}</td>
              <td className="p-3 tabular-nums">{campaign.orgs.toLocaleString('en-US')}</td>
              <td className="p-3 tabular-nums">{campaign.applied.toLocaleString('en-US')} · {dollars(campaign.appliedMicros)}</td>
              <td className="p-3 tabular-nums">{campaign.pending.toLocaleString('en-US')} · {dollars(campaign.pendingMicros)}</td>
              <td className="p-3">{formatInstant(campaign.createdAt, 'date')}<div className="text-xs text-text-tertiary">{campaign.createdBy}</div></td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

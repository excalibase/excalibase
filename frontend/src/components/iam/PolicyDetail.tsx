import { useQuery } from '@tanstack/react-query';
import { listHolders, type Policy } from '../../api/iam';
import { serverErrorMessage } from '../../utils/serverError';

// A policy's document and who holds it, and where.
export function PolicyDetail({ orgId, policy }: Readonly<{ orgId: string; policy: Policy }>) {
  const holders = useQuery({ queryKey: ['iam-holders', orgId, policy.id], queryFn: () => listHolders(orgId, policy.id) });
  return (
    <div className="mt-3 space-y-3">
      <pre data-testid="policy-document" className="p-3 rounded bg-bg-secondary text-xs text-text-primary overflow-x-auto">{JSON.stringify(policy.document, null, 2)}</pre>
      <div data-testid="policy-holders" className="text-xs text-text-secondary">
        <p className="font-medium text-text-primary mb-1">Held by</p>
        {holders.isError && <p role="alert" className="text-bad-text">{serverErrorMessage(holders.error, 'The holders could not be loaded')}</p>}
        {holders.data?.length === 0 && <p>Nobody holds this policy.</p>}
        <ul className="space-y-0.5">
          {holders.data?.map((holder) => (
            <li key={`${holder.kind}:${holder.id}:${holder.scope}`}>
              {holder.email || holder.name} ({holder.kind === 'service_account' ? 'service account' : holder.kind}) at {holder.scope === '*' ? 'the whole organization' : holder.scope}
            </li>
          ))}
        </ul>
      </div>
    </div>
  );
}

import { Link } from 'react-router-dom';
import type { Org } from '../../../api/orgs';
import type { TierConfig } from '../../../api/tiers';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { useOrgCredits } from '../../../api/credits';
import { creditOnItsWay, dollars } from '../../../pages/usage/creditsFormat';
import { planMemory, tierLabel } from '../../../pages/provision/provisionModel';
import { PlanBudgetLeft } from '../../PlanBudgetLeft';

const ROW = 'flex justify-between gap-3';

interface PlanSummaryProps {
  readonly orgs: readonly Org[];
  readonly org: Org | undefined;
  readonly onOrgChange: (orgId: string) => void;
  readonly plan: TierConfig | undefined;
  readonly mysql: boolean;
  readonly orgError?: string;
}

// What the project will cost the organization, read from the plan and the credit balance; nothing is estimated.
export function PlanSummary({ orgs, org, onOrgChange, plan, mysql, orgError }: PlanSummaryProps) {
  const creditsOn = useFeatureEnabled('credits').enabled;
  const credit = useOrgCredits(org?.id, creditsOn).data;
  return (
    <aside aria-label="Plan summary" className="flex max-w-[360px] flex-1 basis-[280px] flex-col gap-2.5 rounded-xl border border-border-primary bg-surface-card p-4 text-[13px]">
      <div className="text-sm font-semibold text-text-primary">Plan summary</div>
      <div className={ROW}>
        <span className="text-text-tertiary">Organization</span>
        {orgs.length > 1
          ? <select aria-label="Organization" value={org?.id ?? ''} onChange={(event) => onOrgChange(event.target.value)} className="inp max-w-[180px] px-2 py-1">
            {!org && <option value="">Select organization...</option>}
            {orgs.map((o) => <option key={o.id} value={o.id}>{o.name}</option>)}
          </select>
          : <span className="text-text-primary">{org?.name ?? '—'}</span>}
      </div>
      {orgError && <p data-testid="org-error" className="text-xs text-red-400">{orgError}</p>}
      <div className={ROW}><span className="text-text-tertiary">Plan</span><span className="text-text-primary">{org ? tierLabel(org.tier) : '—'}</span></div>
      {plan && <div className={ROW}><span className="text-text-tertiary">Database</span><span className="text-right text-text-primary">{plan.cpu} vCPU · {planMemory(plan, mysql)} · {plan.storageSize} storage</span></div>}
      {plan && <div className={ROW}><span className="text-text-tertiary">Instances</span><span className="text-text-primary">{plan.instances}</span></div>}
      {plan?.backupEnabled && <div className={ROW}><span className="text-text-tertiary">Backups</span><span className="text-text-primary">Included</span></div>}
      {credit && (<><div className="h-px bg-border-primary" /><div className={ROW}><span className="text-text-tertiary">Credits left</span><span className="text-text-primary">{dollars(credit.balanceMicros)}</span></div></>)}
      {credit?.trial?.state === 'pending' && <p className="text-xs text-text-tertiary">{creditOnItsWay(credit.trial.amountMicros)}</p>}
      <PlanBudgetLeft orgId={org?.id} />
      <div className="text-xs text-text-tertiary">Projects take their organization&apos;s plan. Limits per plan are listed in <Link to="/usage" className="text-purple-300 hover:underline">Usage &amp; credits</Link>.</div>
    </aside>
  );
}

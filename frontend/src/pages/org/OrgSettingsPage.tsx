import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { updateOrg, type Org } from '../../api/orgs';
import { useOrgCredits } from '../../api/credits';
import { useTiers } from '../../api/tiers';
import { HeldBackupsSection } from '../../components/HeldBackupsSection';
import { Badge } from '../../components/ui/v2/Badge';
import { PageHeader, Alert } from '../../components/ui/v2/PageParts';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { planLabel } from '../../hooks/useMemberOrgs';
import { serverErrorMessage } from '../../utils/serverError';
import { dollars } from '../usage/creditsFormat';
import { OrgDangerZone } from './OrgDangerZone';

interface Props {
  readonly org: Org;
  readonly canUpdate: boolean;
  readonly canDelete: boolean;
  readonly lifecycleOffered: boolean;
  readonly platformAdmin: boolean;
}

const CARD = 'flex flex-col gap-3 rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px]';

function General({ org, canUpdate }: { readonly org: Org; readonly canUpdate: boolean }) {
  const client = useQueryClient();
  const [name, setName] = useState(org.name);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);
  const save = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      const updated = await updateOrg(org.id, { name: name.trim() });
      setName(updated.name);
      setSaved(true);
      void client.invalidateQueries({ queryKey: ['org', org.id] });
      void client.invalidateQueries({ queryKey: ['orgs'] });
      void client.invalidateQueries({ queryKey: ['my-orgs'] });
    } catch (err) {
      setError(serverErrorMessage(err, 'The name was not saved'));
    } finally {
      setBusy(false);
    }
  };
  return (
    <form aria-label="General" className={CARD} onSubmit={(event) => { void save(event); }}>
      <h2 className="text-[15px] font-semibold">General</h2>
      <label className="flex max-w-[420px] flex-col gap-1">Organization name
        <input className="inp" value={name} readOnly={!canUpdate} maxLength={100} onChange={(e) => setName(e.target.value)} />
      </label>
      <label className="flex max-w-[420px] flex-col gap-1">Organization ID
        <input className="inp" value={org.id} readOnly />
      </label>
      {error && <Alert>{error}</Alert>}
      {canUpdate && (
        <div className="flex items-center gap-3">
          <button type="submit" className="pri" disabled={busy || !name.trim() || name.trim() === org.name}>Save</button>
          {saved && <output className="text-ok-text">Saved</output>}
        </div>
      )}
    </form>
  );
}

function Fact({ label, value }: { readonly label: string; readonly value: string }) {
  return <div><div className="text-xs text-text-secondary">{label}</div><div className="text-lg font-semibold">{value}</div></div>;
}

function Plan({ org, platformAdmin }: { readonly org: Org; readonly platformAdmin: boolean }) {
  const client = useQueryClient();
  const credits = useFeatureEnabled('credits').enabled;
  const overview = useOrgCredits(org.id, credits);
  const tier = useTiers().data?.find((t) => t.tier === org.tier);
  const [error, setError] = useState<string | null>(null);
  const changeTier = async (next: string) => {
    setError(null);
    try {
      await updateOrg(org.id, { tier: next });
      void client.invalidateQueries({ queryKey: ['org', org.id] });
      void client.invalidateQueries({ queryKey: ['orgs'] });
    } catch (err) {
      setError(serverErrorMessage(err, 'The tier was not changed'));
    }
  };
  return (
    <section aria-label="Plan" className={CARD}>
      <div className="flex flex-wrap items-center gap-2"><h2 className="text-[15px] font-semibold">Plan</h2><Badge>{planLabel(org.tier)}</Badge></div>
      {platformAdmin && (
        <div className="flex max-w-[420px] flex-col gap-1.5">
          <label htmlFor="org-tier-select">Tier</label>
          <select id="org-tier-select" className="inp" value={org.tier} onChange={(e) => { void changeTier(e.target.value); }}>
            <option value="FREE">Free</option><option value="STANDARD">Standard</option><option value="ENTERPRISE">Enterprise</option>
          </select>
        </div>
      )}
      {error && <Alert>{error}</Alert>}
      <div className="grid gap-3 [grid-template-columns:repeat(auto-fit,minmax(180px,1fr))]">
        {overview.data && <Fact label="Credits left" value={dollars(overview.data.balanceMicros)} />}
        {tier && <Fact label="Database size" value={`${tier.cpu} CPU · ${tier.memory}`} />}
        {tier && <Fact label="Disk per project" value={`${tier.storageSize}, up to ${tier.maxStorageSize}`} />}
        {tier && <Fact label="Apps per project" value={String(tier.maxApps)} />}
      </div>
      <div><Link to="/usage" className="btn">See usage &amp; credits →</Link></div>
    </section>
  );
}

// Organization settings of the board: the name, the plan, billing, held backups and the danger zone.
export function OrgSettingsPage({ org, canUpdate, canDelete, lifecycleOffered, platformAdmin }: Props) {
  return (
    <div className="flex w-full max-w-[900px] flex-col gap-[18px]" data-testid="org-settings-page">
      <PageHeader title="Organization settings" description={org.name} />
      <General org={org} canUpdate={canUpdate} />
      <Plan org={org} platformAdmin={platformAdmin} />
      <section aria-label="Billing" className={CARD}>
        <h2 className="text-[15px] font-semibold">Billing</h2>
        <p className="text-text-secondary">Billing is not set up yet. Payment method, invoices and billing email will appear here when paid plans are available.</p>
        <div><button type="button" className="btn" disabled>Add payment method</button></div>
      </section>
      {canUpdate && <HeldBackupsSection orgId={org.id} />}
      {canDelete && lifecycleOffered && <OrgDangerZone org={org} />}
    </div>
  );
}

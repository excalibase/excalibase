import { useState } from 'react';
import { LoadingRows } from './project/v2/ProjectPage';
import { Save } from 'lucide-react';
import { Button } from './Button';
import { useAdminTiers, useUpdateTier, sortTiers, type TierConfig, type TierConfigInput } from '../api/tiers';
import { serverErrorMessage } from '../utils/serverError';
import { useFeatureEnabled, useSiteGitBuildsEnabled, useSitesEnabled } from '../hooks/useDeploymentMode';

// The server takes the app disk cap in whole Mi or whole Gi; "0Gi" offers no app disks.
const APP_DISK_CAP = /^\d+(Mi|Gi)$/;
const APP_DISK_CAP_HELP = 'The largest disk one container may have, in whole Mi or Gi such as 500Mi or 20Gi (0Gi = none)';

// TierConfigTable is the platform-admin editor for the tier_configs table.
// Tier specs (CPU/RAM/storage/maxProjects/instances/backup) are now DB-backed,
// so edits here take effect on the next provision/scale with no redeploy.
// Listing is available to operators; only platform_admin (canMutate) can save.
export function TierConfigTable({ canMutate }: { readonly canMutate: boolean }) {
  const { data: tiers, isLoading } = useAdminTiers();
  const update = useUpdateTier();
  const { enabled: sitesEnabled } = useSitesEnabled();
  const gitBuildsEnabled = useSiteGitBuildsEnabled();
  const previewsEnabled = gitBuildsEnabled;
  const { enabled: appBuildsEnabled } = useFeatureEnabled('appgitbuilds');
  const appPreviewsEnabled = appBuildsEnabled;

  // Local draft of edits keyed by tier. A row with no entry renders the server
  // value (see `toInput` fallback below), so there's no need to pre-seed from
  // an effect — edits merge onto the row's current effective value.
  const [draft, setDraft] = useState<Record<string, TierConfigInput>>({});

  const toInput = (t: TierConfig): TierConfigInput => ({
    maxProjects: t.maxProjects, instances: t.instances, storageSize: t.storageSize, maxStorageSize: t.maxStorageSize,
    maxAppDiskSize: t.maxAppDiskSize, maxApps: t.maxApps,
    memory: t.memory, cpu: t.cpu, backupEnabled: t.backupEnabled,
    autoPauseAfterDays: t.autoPauseAfterDays ?? 0,
    maxSites: t.maxSites, maxSiteDeployBytes: t.maxSiteDeployBytes, maxSiteFiles: t.maxSiteFiles,
    maxSiteFileBytes: t.maxSiteFileBytes, maxSiteDeploysPerHour: t.maxSiteDeploysPerHour,
    maxSiteCustomDomains: t.maxSiteCustomDomains, maxSitePreviews: t.maxSitePreviews, maxAppPreviews: t.maxAppPreviews,
    siteBuildCpuMillis: t.siteBuildCpuMillis, siteBuildMemory: t.siteBuildMemory, siteBuildDisk: t.siteBuildDisk,
    siteBuildTimeoutSeconds: t.siteBuildTimeoutSeconds, siteBuildConcurrency: t.siteBuildConcurrency,
    // The server shows app build limits only while appgitbuilds is on; off, none are sent back.
    ...(appBuildsEnabled ? {
      appBuildCpuMillis: t.appBuildCpuMillis, appBuildMemory: t.appBuildMemory, appBuildDisk: t.appBuildDisk,
      appBuildTimeoutSeconds: t.appBuildTimeoutSeconds, appBuildConcurrency: t.appBuildConcurrency,
      appBuildMaxImage: t.appBuildMaxImage, appBuildMaxPerHour: t.appBuildMaxPerHour,
    } : {}),
  });

  // An app build needs at least a minute, a memory size and one build an hour; the server checks the bounds.
  const appBuildValid = (d: TierConfigInput): boolean =>
    !appBuildsEnabled || ((d.appBuildTimeoutSeconds ?? 0) >= 60 && (d.appBuildMemory ?? '').trim() !== '' &&
      (d.appBuildMaxPerHour ?? 0) >= 1);

  const setField = (tier: string, base: TierConfigInput, patch: Partial<TierConfigInput>) =>
    setDraft((d) => ({ ...d, [tier]: { ...base, ...patch } }));

  const isDirty = (t: TierConfig): boolean => {
    const d = draft[t.tier];
    if (d == null) return false;
    return (
      d.cpu !== t.cpu || d.memory !== t.memory || d.storageSize !== t.storageSize || d.maxStorageSize !== t.maxStorageSize ||
      d.maxAppDiskSize !== t.maxAppDiskSize || d.maxApps !== t.maxApps ||
      d.maxProjects !== t.maxProjects || d.instances !== t.instances || d.backupEnabled !== t.backupEnabled ||
      d.autoPauseAfterDays !== (t.autoPauseAfterDays ?? 0) ||
      d.maxSites !== t.maxSites || d.maxSiteDeploysPerHour !== t.maxSiteDeploysPerHour ||
      d.maxSiteCustomDomains !== t.maxSiteCustomDomains || d.maxSitePreviews !== t.maxSitePreviews || d.maxAppPreviews !== t.maxAppPreviews ||
      d.siteBuildMemory !== t.siteBuildMemory || d.siteBuildTimeoutSeconds !== t.siteBuildTimeoutSeconds ||
      d.appBuildMemory !== t.appBuildMemory || d.appBuildTimeoutSeconds !== t.appBuildTimeoutSeconds ||
      d.appBuildMaxPerHour !== t.appBuildMaxPerHour
    );
  };

  const save = async (t: TierConfig) => {
    const body = draft[t.tier];
    if (body == null) return;
    try {
      await update.mutateAsync({ tier: t.tier, body, version: t.version });
    } catch (e: unknown) {
      const err = e as { response?: { status?: number; data?: { error?: string } }; message?: string };
      if (err.response?.status === 412) {
        setDraft(({ [t.tier]: _stale, ...rest }) => rest);
        alert(`${t.tier} was changed by someone else while you edited it. The plan was reloaded; make your change again.`);
        return;
      }
      alert(`Save failed: ${serverErrorMessage(err, 'no reason given')}`);
    }
  };

  return (
    <div className="bg-surface-card border border-border-primary rounded-xl overflow-hidden">
      <div className="px-6 py-4 border-b border-border-primary">
        <h2 className="text-lg font-semibold">Tier configuration</h2>
        <p className="text-xs text-text-tertiary mt-0.5">
          DB-backed CPU / RAM / storage per tier. Changes apply to new provisions and tier scales — no redeploy.
          {!canMutate && ' Read-only (platform_admin required to edit).'}
        </p>
      </div>
      {isLoading && (
        <LoadingRows label="Loading plans" />
      )}
      {!isLoading && (
        <table className="w-full text-sm">
          <thead>
            <tr className="text-text-tertiary border-b border-border-primary bg-bg-secondary">
              <th className="text-left px-6 py-3 font-medium">Tier</th>
              <th className="text-left px-4 py-3 font-medium">vCPU</th>
              <th className="text-left px-4 py-3 font-medium">Memory</th>
              <th className="text-left px-4 py-3 font-medium">Storage</th>
              <th className="text-left px-4 py-3 font-medium" title="The most a project may grow its disk to">Max storage</th>
              <th className="text-left px-4 py-3 font-medium" title={APP_DISK_CAP_HELP}>Max app disk</th>
              <th className="text-left px-4 py-3 font-medium" title="How many containers one project may hold (0 = none)">Max apps</th>
              <th className="text-left px-4 py-3 font-medium">Instances</th>
              <th className="text-left px-4 py-3 font-medium">Max projects</th>
              <th className="text-left px-4 py-3 font-medium">Backup</th>
              <th className="text-left px-4 py-3 font-medium" title="Idle days before auto-pause (0 = never)">Auto-pause (days)</th>
              {sitesEnabled && (
                <>
                  <th className="text-left px-4 py-3 font-medium" title="How many sites one project may hold (0 = none); deploy size and file limits are set through the API">Max sites</th>
                  <th className="text-left px-4 py-3 font-medium" title="How many site deploys one project may start in any hour">Site deploys/h</th>
                  <th className="text-left px-4 py-3 font-medium" title="How many custom domains one project's sites may hold (0 = none); Cloudflare includes 100 per zone and bills each one after">Custom domains</th>
                </>
              )}
              {gitBuildsEnabled && (
                <>
                  <th className="text-left px-4 py-3 font-medium" title="Memory of one git build of a site; CPU, disk and concurrency are set through the API">Build memory</th>
                  <th className="text-left px-4 py-3 font-medium" title="How long one git build of a site may run">Build minutes</th>
                </>
              )}
              {previewsEnabled && (
                <th className="text-left px-4 py-3 font-medium" title="How many branch and pull-request previews one project's sites may hold at once (0 = none); each is a Worker script">Previews</th>
              )}
              {appPreviewsEnabled && (
                <th className="text-left px-4 py-3 font-medium" title="How many pull-request previews a project may hold at once, across its apps (0 = none); each is a running container">App previews</th>
              )}
              {appBuildsEnabled && (
                <>
                  <th className="text-left px-4 py-3 font-medium" title="Memory of one git build of an app; CPU, disk, image size and concurrency are set through the API">App build memory</th>
                  <th className="text-left px-4 py-3 font-medium" title="How long one git build of an app may run">App build minutes</th>
                  <th className="text-left px-4 py-3 font-medium" title="How many app builds one project may queue in any hour; a push past it is kept as a failed build">App builds/h</th>
                </>
              )}
              <th className="px-4 py-3" />
            </tr>
          </thead>
          <tbody>
            {sortTiers(tiers ?? []).map((t) => {
              const d = draft[t.tier] ?? toInput(t);
              const capValid = APP_DISK_CAP.test(d.maxAppDiskSize);
              return (
                <tr key={t.tier} className="border-b border-border-primary last:border-b-0">
                  <td className="px-6 py-3 font-medium uppercase text-xs">{t.tier}</td>
                  <td className="px-4 py-3"><QtyInput value={d.cpu} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { cpu: v })} placeholder="0.5" /></td>
                  <td className="px-4 py-3"><QtyInput value={d.memory} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { memory: v })} placeholder="4Gi" /></td>
                  <td className="px-4 py-3"><QtyInput value={d.storageSize} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { storageSize: v })} placeholder="50Gi" /></td>
                  <td className="px-4 py-3"><QtyInput value={d.maxStorageSize} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { maxStorageSize: v })} placeholder="500Gi" /></td>
                  <td className="px-4 py-3">
                    <QtyInput value={d.maxAppDiskSize} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { maxAppDiskSize: v })} placeholder="500Mi" />
                    {!capValid && (
                      <p className="mt-1 text-xs text-bad-text" data-testid={`app-disk-cap-error-${t.tier}`}>Whole Mi or whole Gi</p>
                    )}
                  </td>
                  <td className="px-4 py-3"><NumInput label={`Max apps for ${t.tier}`} value={d.maxApps} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { maxApps: v })} /></td>
                  <td className="px-4 py-3"><NumInput value={d.instances} disabled={!canMutate} min={1} onChange={(v) => setField(t.tier, d, { instances: v })} /></td>
                  <td className="px-4 py-3">
                    <NumInput value={d.maxProjects} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { maxProjects: v })} />
                    {t.maxProjectsSource === 'planBudget' && (
                      <p className="mt-1 text-xs text-warn-text" data-testid={`max-projects-source-${t.tier}`}>
                        {t.maxProjectsInForce} in force: the plan budget sets it (PLANBUDGET_{t.tier}_MAX_PROJECTS), so this number has no effect.
                      </p>
                    )}
                  </td>
                  <td className="px-4 py-3">
                    <input
                      type="checkbox"
                      checked={d.backupEnabled}
                      disabled={!canMutate}
                      onChange={(e) => setField(t.tier, d, { backupEnabled: e.target.checked })}
                      className="h-4 w-4 accent-accent-primary disabled:opacity-50"
                    />
                  </td>
                  <td className="px-4 py-3"><NumInput value={d.autoPauseAfterDays} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { autoPauseAfterDays: v })} /></td>
                  {sitesEnabled && (
                    <>
                      <td className="px-4 py-3"><NumInput label={`Max sites for ${t.tier}`} value={d.maxSites} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { maxSites: v })} /></td>
                      <td className="px-4 py-3"><NumInput label={`Site deploys an hour for ${t.tier}`} value={d.maxSiteDeploysPerHour} disabled={!canMutate} min={1} onChange={(v) => setField(t.tier, d, { maxSiteDeploysPerHour: v })} /></td>
                      <td className="px-4 py-3"><NumInput label={`Custom domains per project for ${t.tier}`} value={d.maxSiteCustomDomains} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { maxSiteCustomDomains: v })} /></td>
                    </>
                  )}
                  {gitBuildsEnabled && (
                    <>
                      <td className="px-4 py-3"><QtyInput label={`Build memory for ${t.tier}`} value={d.siteBuildMemory ?? ''} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { siteBuildMemory: v })} placeholder="4Gi" /></td>
                      <td className="px-4 py-3"><NumInput label={`Build minutes for ${t.tier}`} value={Math.round((d.siteBuildTimeoutSeconds ?? 0) / 60)} disabled={!canMutate} min={1} onChange={(v) => setField(t.tier, d, { siteBuildTimeoutSeconds: v * 60 })} /></td>
                    </>
                  )}
                  {previewsEnabled && (
                    <td className="px-4 py-3"><NumInput label={`Live previews per project for ${t.tier}`} value={d.maxSitePreviews ?? 0} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { maxSitePreviews: v })} /></td>
                  )}
                  {appPreviewsEnabled && (
                    <td className="px-4 py-3"><NumInput label={`Live app previews for ${t.tier}`} value={d.maxAppPreviews ?? 0} disabled={!canMutate} min={0} onChange={(v) => setField(t.tier, d, { maxAppPreviews: v })} /></td>
                  )}
                  {appBuildsEnabled && (
                    <>
                      <td className="px-4 py-3"><QtyInput label={`App build memory for ${t.tier}`} value={d.appBuildMemory ?? ''} disabled={!canMutate} onChange={(v) => setField(t.tier, d, { appBuildMemory: v })} placeholder="8Gi" /></td>
                      <td className="px-4 py-3"><NumInput label={`App build minutes for ${t.tier}`} value={Math.round((d.appBuildTimeoutSeconds ?? 0) / 60)} disabled={!canMutate} min={1} onChange={(v) => setField(t.tier, d, { appBuildTimeoutSeconds: v * 60 })} /></td>
                      <td className="px-4 py-3"><NumInput label={`App builds an hour for ${t.tier}`} value={d.appBuildMaxPerHour ?? 0} disabled={!canMutate} min={1} onChange={(v) => setField(t.tier, d, { appBuildMaxPerHour: v })} /></td>
                    </>
                  )}
                  <td className="px-4 py-3 text-right">
                    <Button
                      size="sm"
                      disabled={!canMutate || !isDirty(t) || !capValid || !appBuildValid(d) || update.isPending}
                      onClick={() => save(t)}
                    >
                      <Save className="w-3.5 h-3.5 mr-1" />
                      Save
                    </Button>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </div>
  );
}

function QtyInput({ value, onChange, disabled, placeholder, label }: { readonly value: string; readonly onChange: (v: string) => void; readonly disabled?: boolean; readonly placeholder?: string; readonly label?: string }) {
  return (
    <input
      type="text"
      aria-label={label}
      value={value}
      placeholder={placeholder}
      disabled={disabled}
      onChange={(e) => onChange(e.target.value)}
      className="w-20 px-2 py-1 rounded-md bg-bg-tertiary border border-border-primary text-text-primary disabled:opacity-50 focus:outline-none focus:border-accent-primary"
    />
  );
}

function NumInput({ value, onChange, disabled, min, label }: { readonly value: number; readonly onChange: (v: number) => void; readonly disabled?: boolean; readonly min?: number; readonly label?: string }) {
  return (
    <input
      type="number"
      aria-label={label}
      value={value}
      min={min}
      disabled={disabled}
      onChange={(e) => onChange(Number(e.target.value))}
      className="w-16 px-2 py-1 rounded-md bg-bg-tertiary border border-border-primary text-text-primary disabled:opacity-50 focus:outline-none focus:border-accent-primary"
    />
  );
}

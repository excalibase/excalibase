import type { SiteDeploy } from '../../../../api/sites';
import { formatBytes } from '../../../../utils/formatBytes';
import type { Tone } from '../../../containers/appCopy';

export interface SiteDeployRow {
  readonly id: string;
  readonly status: string;
  readonly tone: Tone;
  readonly note: string;
  readonly files: string;
  readonly who: string;
  readonly createdAt: string;
  readonly label?: string;
  readonly action: { readonly label: 'Roll back'; readonly id: string } | null;
}

const who = (deploy: SiteDeploy): string => {
  if (deploy.deployTokenName) return `${deploy.deployTokenName} (CI)`;
  return deploy.createdByName ?? 'A removed account';
};

const files = (deploy: SiteDeploy): string =>
  `${deploy.fileCount} ${deploy.fileCount === 1 ? 'file' : 'files'} · ${formatBytes(deploy.totalBytes)}`;

function describe(deploy: SiteDeploy, liveElsewhere: boolean): Pick<SiteDeployRow, 'status' | 'tone' | 'note'> {
  if (deploy.live) return { status: 'Live', tone: 'success', note: 'Current version' };
  if (deploy.status === 'PENDING') return { status: 'Publishing', tone: 'progress', note: '' };
  if (deploy.status === 'FAILED') {
    const reason = deploy.failureReason ?? 'The deploy failed';
    return { status: 'Failed', tone: 'error', note: liveElsewhere ? `${reason}. The previous version stays live.` : reason };
  }
  return { status: 'Replaced', tone: 'neutral', note: '' };
}

// The deploys of a site as the table shows them, newest first. Only a finished deploy that is not live can be rolled back to.
export function siteDeployRows(deploys: readonly SiteDeploy[]): SiteDeployRow[] {
  const liveElsewhere = deploys.some((d) => d.live);
  return deploys.map((deploy) => ({
    id: deploy.id, files: files(deploy), who: who(deploy), createdAt: deploy.createdAt, label: deploy.label,
    ...describe(deploy, liveElsewhere),
    action: deploy.status === 'SUCCEEDED' && !deploy.live ? { label: 'Roll back', id: deploy.id } : null,
  }));
}

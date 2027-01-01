import type { Deploy } from '../../../../api/apps';
import { deployStatus, canRollBack, onPlatformRegistry, plainFailureReason, wasPaused, type Tone } from '../../../containers/appCopy';
import { redeployLabel } from '../../../containers/pipelineCopy';

export interface DeployAction {
  readonly label: 'Deploy' | 'Redeploy' | 'Retry' | 'Roll back';
  readonly id: string;
}

export interface DeployRowView {
  readonly id: string;
  readonly revision: number;
  readonly status: string;
  readonly tone: Tone;
  readonly note: string;
  readonly image: string;
  readonly who: string;
  readonly createdAt: string;
  readonly action: DeployAction | null;
}

const MOVING = new Set<Deploy['status']>(['pending', 'rolling', 'canary']);

// The name of an account the viewer may see, by its id.
export type NameOf = (userId: string) => string | undefined;

function who(deploy: Deploy, nameOf: NameOf): string {
  if (deploy.source === 'image-watcher') return 'Image watcher';
  if (deploy.source === 'git-build') return 'Git build';
  const name = nameOf(deploy.createdBy) ?? 'Another account';
  return deploy.source === 'api' ? `${name} (CI)` : name;
}

function describe(deploy: Deploy, serving: boolean, liveBefore: boolean): { status: string; tone: Tone; note: string } {
  if (deploy.status === 'succeeded') {
    return serving
      ? { status: 'Live', tone: 'success', note: 'Current version' }
      : { status: 'Succeeded', tone: 'neutral', note: 'Replaced by a newer deploy' };
  }
  const { label, tone } = deployStatus(deploy);
  if (deploy.status !== 'failed') return { status: label, tone, note: '' };
  const reason = plainFailureReason(deploy.failureReason);
  return { status: label, tone, note: liveBefore ? `${reason} The previous version stayed live.` : reason };
}

function actionFor(deploy: Deploy, serving: boolean, allowed: boolean): DeployAction | null {
  if (MOVING.has(deploy.status) || !allowed) return null;
  if (serving) return { label: 'Redeploy', id: deploy.id };
  if (wasPaused(deploy)) return { label: 'Deploy', id: deploy.id };
  return { label: deploy.status === 'failed' ? 'Retry' : 'Roll back', id: deploy.id };
}

// The history, newest first, as the Deploys table shows it. The live version is
// the newest deploy that succeeded; a failed one never replaces it.
export function deployRows(deploys: readonly Deploy[], nameOf: NameOf = () => undefined): DeployRowView[] {
  const list = [...deploys];
  const servingId = list.find((d) => d.status === 'succeeded')?.id;
  const windowed = onPlatformRegistry(list);
  return list.map((deploy, index) => {
    const serving = deploy.id === servingId;
    const liveBefore = servingId !== undefined && list.findIndex((d) => d.id === servingId) > index;
    const allowed = canRollBack(index, serving, windowed(deploy));
    const shown = describe(deploy, serving, liveBefore);
    const note = [redeployLabel(deploy, list), shown.note].filter(Boolean).join(' · ');
    return {
      id: deploy.id, revision: deploy.revision, image: deploy.image, who: who(deploy, nameOf), createdAt: deploy.createdAt,
      ...shown, note, action: actionFor(deploy, serving, allowed),
    };
  });
}

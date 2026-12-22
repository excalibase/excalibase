import type { Deploy } from '../../api/apps';
import { parseInstant } from '../../utils/instant';

// The first twelve hex characters, as registries and docker show a digest.
export function shortDigest(digest?: string): string {
  if (!digest) return '';
  return digest.slice(digest.indexOf(':') + 1, digest.indexOf(':') + 13);
}

export function deploySourceLabel(deploy: Deploy): string {
  switch (deploy.source) {
    case 'studio':
      return 'Studio';
    case 'api':
      return deploy.commitSha ? `CI · ${deploy.commitSha.slice(0, 7)}` : 'API';
    case 'image-watcher':
      return 'Image watcher';
    default:
      return 'Not recorded';
  }
}

// How long the deploy took to finish; empty while it runs.
export function deployDuration(deploy: Deploy): string {
  if (!deploy.finishedAt) return '';
  const seconds = Math.max(
    0,
    Math.round((parseInstant(deploy.finishedAt) - parseInstant(deploy.createdAt)) / 1000),
  );
  if (Number.isNaN(seconds)) return '';
  if (seconds < 60) return `${seconds}s`;
  return `${Math.floor(seconds / 60)}m ${String(seconds % 60).padStart(2, '0')}s`;
}

// What the deploy ran, as the caller named it with the digest it resolved to.
export function deployImageLabel(deploy: Deploy): string {
  if (deploy.imageRef && deploy.digest) return `${deploy.imageRef} → ${shortDigest(deploy.digest)}`;
  return deploy.image;
}

// A retry, redeploy and roll back run a deploy's stored settings; every screen says so in these words.
const RERUN_VALUES = 'Secret variables and references use their current value. To use the current variables, use Deploy.';

export function rerunText(revision: number): string {
  return `Runs revision ${revision} again with the variables it had. ${RERUN_VALUES}`;
}

export const RERUN_NOTE = `A retry, redeploy or roll back runs that revision again with the variables it had. ${RERUN_VALUES}`;

// Which earlier revision a redeploy ran again; empty for any other deploy.
export function redeployLabel(deploy: Deploy, deploys: readonly Deploy[]): string {
  if (!deploy.redeployOf) return '';
  const source = deploys.find((other) => other.id === deploy.redeployOf);
  return source ? `Redeploy of revision ${source.revision}` : 'Redeploy of an earlier revision';
}

export const PORT_VARIABLE_NOTE = "PORT is passed to your app as you set it. It does not change the port the platform sends traffic to, which is set in the app's settings.";

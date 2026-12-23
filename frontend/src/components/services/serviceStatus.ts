import type { DatabaseInstance } from '../../types';
import type { Tone } from '../containers/appCopy';
import { isRestoreInterrupted } from '../../utils/restoreState';

export interface ServiceStatus {
  label: string;
  tone: Tone;
}

// The database's own lifecycle status. Nothing here looks at the containers:
// each service on the project overview reports only its own state.
const DATABASE_STATUS: Record<string, ServiceStatus> = {
  ACTIVE: { label: 'Running', tone: 'success' },
  PROVISIONING: { label: 'Provisioning', tone: 'progress' },
  FAILED: { label: 'Failed', tone: 'error' },
  PAUSED: { label: 'Paused', tone: 'warning' },
  PAUSING: { label: 'Pausing', tone: 'progress' },
  RESUMING: { label: 'Resuming', tone: 'progress' },
  RESTORING: { label: 'Restoring', tone: 'progress' },
  UPGRADING: { label: 'Upgrading', tone: 'progress' },
  PENDING_DELETION: { label: 'Scheduled for deletion', tone: 'warning' },
  DELETING: { label: 'Deleting', tone: 'progress' },
};

export function databaseServiceStatus(
  project: Pick<DatabaseInstance, 'status' | 'currentStage' | 'noDatabase' | 'databaseState'> & { readonly currentStep?: string },
): ServiceStatus {
  // A project created without a database (EXC-426) is running; it just has
  // no database service to report on.
  if (project.noDatabase && project.status === 'ACTIVE') return { label: 'No database', tone: 'neutral' };
  if (project.currentStage === 'FAILED') return DATABASE_STATUS.FAILED;
  if (isRestoreInterrupted(project)) return { label: 'Restore interrupted', tone: 'error' };
  if (project.databaseState === 'DOWN') return { label: 'Down', tone: 'error' };
  if (project.databaseState === 'UNKNOWN') return { label: 'Unknown', tone: 'neutral' };
  return DATABASE_STATUS[project.status] ?? { label: project.status, tone: 'neutral' };
}

// Words for a status shown as plain text (the container page's service rows). A status named here uses the platform's
// own words; any other is spaced and capitalised, so a raw status such as PENDING_DELETION never reaches a customer.
const SERVICE_STATUS_WORDS: Record<string, string> = {
  PENDING_DELETION: DATABASE_STATUS.PENDING_DELETION.label,
  DELETING: DATABASE_STATUS.DELETING.label,
  BACKUPS_PENDING_DELETE: 'Deleted, backups pending purge',
};

export function serviceStatusLabel(status: string): string {
  const known = SERVICE_STATUS_WORDS[status];
  if (known) return known;
  const spaced = status.replaceAll('_', ' ').toLowerCase();
  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}

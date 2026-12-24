import type { DatabaseInstance } from '../types';

// What a restore left to tell: why a project is stopped, and the backups taken
// of a stopped project's database before it was replaced.
export function RestoreNotice({ project }: { readonly project: DatabaseInstance }) {
  const stopped = project.status === 'RESTORING' && project.currentStep === 'RESTORE_INTERRUPTED';
  const said = stopped ? project.failureMessage : undefined;
  const copies = project.savedCopies ?? [];
  if (!said && copies.length === 0) return null;
  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4 mb-6" data-testid="restore-notice">
      {said && <p className="text-sm text-text-primary break-words">{said}</p>}
      {copies.length > 0 && (
        <ul className="text-xs text-text-secondary space-y-1">
          {copies.map((copy) => (
            <li key={copy.backupId} className="break-words">
              Saved before a restore replaced the database: backup {copy.backupId}, which holds what was written
              until {copy.writtenUntil}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

import { Fragment } from 'react';
import { Link } from 'react-router-dom';
import { AlertTriangle } from 'lucide-react';
import { useInstance } from '../../hooks/useProvisioning';
import { isDeletionProtected } from '../../utils/deletionProtection';
import { backupsPath, isRestoreInterrupted, restoreInterruptedSentence } from '../../utils/restoreState';
import type { DatabaseInstance } from '../../types';

const LINK = 'text-purple-400 hover:underline focus-visible:underline';

// The server's sentence about an interrupted restore, with the two places it can send someone: Backups, and the
// settings page where a project that cannot be restored again is deleted.
export function RestoreInterruptedNotice({ project, name }: { readonly project: DatabaseInstance; readonly name?: string }) {
  const sentence = restoreInterruptedSentence(project);
  const backups = <Link to={backupsPath(project.projectId)} className={LINK}>Open Backups</Link>;
  const settings = <Link to={`/project/${project.projectId}/settings`} className={LINK}>Project settings</Link>;
  // Where it says not to restore again, the way to a new restore is not the first one offered.
  const links = sentence.includes('Do not restore again') ? [settings, backups] : [backups, settings];
  return (
    <div role="alert" className="flex items-start gap-3 rounded-lg border border-red-500/40 bg-red-500/10 p-3 text-sm">
      <AlertTriangle className="mt-0.5 h-4 w-4 flex-shrink-0 text-red-400" aria-hidden="true" />
      <div className="min-w-0 space-y-1">
        <p className="font-semibold text-red-400">{name ? `${name}: the restore was interrupted` : 'The restore was interrupted'}</p>
        <p className="break-words text-text-primary">{sentence}</p>
        {isDeletionProtected(project) && <p className="text-text-primary">To delete it, turn off deletion protection in Project settings first.</p>}
        <p className="flex flex-wrap gap-x-4 gap-y-1">
          {links.map((link) => <Fragment key={link.props.to}>{link}</Fragment>)}
        </p>
      </div>
    </div>
  );
}

// Above every page of the project, so no page is left showing only "being restored".
export function RestoreInterruptedBanner({ projectId }: { readonly projectId: string }) {
  const { data: project } = useInstance(projectId);
  if (!project || !isRestoreInterrupted(project)) return null;
  return (
    <div className="max-h-[40vh] flex-shrink-0 overflow-y-auto px-4 pt-3">
      <RestoreInterruptedNotice project={project} />
    </div>
  );
}

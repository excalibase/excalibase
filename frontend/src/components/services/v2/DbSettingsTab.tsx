import { Link } from 'react-router-dom';
import { useFeatures } from '../../../hooks/useDeploymentMode';
import { ClusterSettingsCard } from '../../ClusterSettingsCard';
import { MajorUpgradeCard } from '../../MajorUpgradeCard';
import { MaintenanceCard } from '../../MaintenanceCard';
import { MinorUpgradeCard } from '../../MinorUpgradeCard';
import { hasMaintenanceWindow, isMySQLProject } from '../../../utils/engine';
import type { DatabaseInstance } from '../../../types';
import { isRestoreInterrupted } from '../../../utils/restoreState';
import { Notice } from './sections';

// The database's own settings. Project-wide ones (allowed origins, app
// network) stay on the project's Settings page.
export function DbSettingsTab({ project }: { readonly project: DatabaseInstance }) {
  const { maintenanceupdates } = useFeatures();
  const postgres = !isMySQLProject(project);
  return (
    <div className="space-y-6" data-testid="db-settings">
      {isRestoreInterrupted(project) ? (
        <Notice>The restore was interrupted. Database settings are back once a restore has completed.</Notice>
      ) : (
        <>
          <MinorUpgradeCard project={project} />
          {maintenanceupdates && hasMaintenanceWindow(project) && <MaintenanceCard project={project} />}
          <MajorUpgradeCard project={project} />
          {postgres && <ClusterSettingsCard project={project} />}
        </>
      )}
      <p className="text-xs text-text-tertiary">
        Allowed origins, networking between apps and the project&apos;s other settings are on the{' '}
        <Link to={`/project/${project.projectId}/settings`} className="text-purple-400 hover:underline">project settings page</Link>.
      </p>
    </div>
  );
}

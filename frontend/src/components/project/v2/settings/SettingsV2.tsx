import { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { api } from '../../../../api/client';
import { useDeprovisionDatabase } from '../../../../hooks/useProvisioning';
import { useFeatures } from '../../../../hooks/useDeploymentMode';
import { useProjectEndpoint } from '../../../../api/projectEndpoint';
import { EventsToCheckNotice } from '../../../EventsToCheckNotice';
import { DeleteDatabaseModal } from '../../../containers/DeleteDatabaseModal';
import { ConnectionStrings } from '../../../ConnectionStrings';
import { ConnectSnippets } from '../../../ConnectSnippets';
import { PublicPortCard } from '../../../PublicPortCard';
import { ReadAddressCard } from '../../../ReadAddressCard';
import { ReadReplicasCard } from '../../../ReadReplicasCard';
import { AppNetworkSection } from '../../../AppNetworkCard';
import { CorsOriginsCard } from '../../../CorsOriginsCard';
import { SharedVariablesSection } from '../../../SharedVariablesCard';
import { MinorUpgradeCard } from '../../../MinorUpgradeCard';
import { MajorUpgradeCard } from '../../../MajorUpgradeCard';
import { MaintenanceCard } from '../../../MaintenanceCard';
import { ClusterSettingsCard } from '../../../ClusterSettingsCard';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { HeadingShiftProvider } from '../../../ui/Heading';
import { isDeletionProtected } from '../../../../utils/deletionProtection';
import { serverErrorMessage } from '../../../../utils/serverError';
import { hasMaintenanceWindow, isMySQLProject, isAddingDatabase } from '../../../../utils/engine';
import { DatabaseBeingAdded } from '../../../DatabaseBeingAdded';
import type { DatabaseInstance } from '../../../../types';
import { isRestoreInterrupted } from '../../../../utils/restoreState';
import { LoadingRows, PageSection, ProjectPage } from '../ProjectPage';
import { DangerCard } from './DangerCard';
import { LifecycleCard } from './LifecycleCard';
import { FailedBanner } from './FailedBanner';
import { BackupConfigCard, ProjectFactsCard } from './ProjectFacts';
import { RoleHidden } from '../../../shared/RoleHidden';
import { useRefusedParts } from '../../../../hooks/useRefusedParts';

// The project's own settings: connection, networking, backups, upgrades, pause and delete. What belongs to one
// database alone (upgrades, copies) is also in that database's panel; this page keeps every control the v1 page had.
export function SettingsV2() {
  const { projectId } = useParams<{ projectId: string }>();
  const { data: project, isLoading, error, refetch } = useQuery({
    queryKey: ['project', projectId],
    queryFn: async () => (await api.get<DatabaseInstance>(`/provision/${projectId}`)).data,
    enabled: !!projectId,
    // A restore ends without this page doing anything; the cards it hides come back when it does.
    refetchInterval: (query) => (query.state.data?.status === 'RESTORING' ? 3000 : false),
  });
  if (error && !project) {
    return (
      <ProjectPage testId="settings-load-error" title="Settings">
        <ErrorState title="The project could not be loaded" onRetry={() => { void refetch(); }}>
          <span role="presentation">{serverErrorMessage(error, 'Nothing was changed; try again in a moment.')}</span>
        </ErrorState>
      </ProjectPage>
    );
  }
  if (isLoading || !project) {
    return <ProjectPage testId="settings-loading" title="Settings"><LoadingRows label="Loading the project" /></ProjectPage>;
  }
  return <SettingsBody project={project} />;
}

function SettingsBody({ project }: { readonly project: DatabaseInstance }) {
  const navigate = useNavigate();
  const [showDelete, setShowDelete] = useState(false);
  const deprovision = useDeprovisionDatabase();
  const { maintenanceupdates } = useFeatures();
  const noDatabase = project.noDatabase === true;
  const mysql = isMySQLProject(project);
  const postgres = !noDatabase && !mysql;
  // The cards that read the database only answer "being restored" then; the notice above the page says what is true.
  const interrupted = isRestoreInterrupted(project);
  // Every read and change of these cards is refused until the deletion is cancelled; the danger zone says that once.
  const leaving = project.status === 'PENDING_DELETION';
  const endpoint = useProjectEndpoint(noDatabase || leaving ? undefined : project.projectId);
  const id = project.projectId;
  const database = !noDatabase && !leaving;
  const refused = useRefusedParts(id, { database, readAddress: database && !interrupted, origins: !leaving });
  return (
    <ProjectPage testId="settings-page" title="Settings" description="Connection, backups, upgrades and deleting this project.">
      <HeadingShiftProvider by={2}>
        {project.status === 'FAILED' && <FailedBanner project={project} />}
        <EventsToCheckNotice project={project} />
        {noDatabase && (
          !isAddingDatabase(project) && <p className="rounded-lg border border-border-primary bg-bg-secondary px-4 py-3 text-sm text-text-secondary" data-testid="settings-no-database">
            This project has no database, so it has no connection details, public port, backups or database settings.{' '}
            {project.canAddDatabase && !leaving && <Link to={`/project/${id}/database/add`} className="text-accent-primary-hover underline">Add a database</Link>}
          </p>
        )}
        {isAddingDatabase(project) && <DatabaseBeingAdded />}
        {!leaving && <RoleHidden projectId={id} admin={noDatabase ? undefined : 'Connection details'} refused={refused} />}
        {postgres && !leaving && (
          <PageSection id="settings-connect" title="Connect to your project" testId="connect-section"><ConnectSnippets projectId={id} /></PageSection>
        )}
        {!noDatabase && !interrupted && !leaving && (
          <>
            <ConnectionStrings projectId={id} documentDb={postgres && project.documentDb === true} endpoint={endpoint.data} />
            <PublicPortCard projectId={id} status={project.status} />
            <div className="empty:hidden"><ReadAddressCard projectId={id} status={project.status} /></div>
            {postgres && <div className="empty:hidden"><ReadReplicasCard projectId={id} /></div>}
          </>
        )}
        {!leaving && (
          <>
            <AppNetworkSection projectId={id} status={project.status} />
            <SharedVariablesSection projectId={id} />
            <CorsOriginsCard projectId={id} />
          </>
        )}
        <ProjectFactsCard project={project} />
        {!noDatabase && (
          <>
            <BackupConfigCard project={project} />
            {!interrupted && !leaving && (
              <>
                <MinorUpgradeCard project={project} />
                {maintenanceupdates && postgres && hasMaintenanceWindow(project) && <MaintenanceCard project={project} />}
                <MajorUpgradeCard project={project} />
                <ClusterSettingsCard project={project} />
              </>
            )}
            <LifecycleCard project={project} />
          </>
        )}
        <DangerCard project={project} protectedFromDeletion={isDeletionProtected(project)} onDelete={() => setShowDelete(true)}
          deleting={deprovision.isPending} deleteError={deprovision.error} />
      </HeadingShiftProvider>
      <DeleteDatabaseModal open={showDelete} project={project} onClose={() => setShowDelete(false)} loading={deprovision.isPending}
        legacyMessage={`This stops "${id}" now and permanently deletes it and all associated data after 7 days. An org owner can cancel until then.`}
        onConfirm={(told) => deprovision.mutate({ projectId: id, ...told }, { onSuccess: () => navigate('/instances'), onError: () => setShowDelete(false) })} />
    </ProjectPage>
  );
}

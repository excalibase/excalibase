import { useCallback, useMemo } from 'react';
import { useLoadPartsWhenIdle } from '../hooks/useLoadPartsWhenIdle';
import { useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate, useParams, useSearchParams, type To } from 'react-router-dom';
import { apiErrorMessage } from '../api/apps';
import { DatabaseBeingAdded, DatabasePasswordNote } from '../components/DatabaseBeingAdded';
import { isAddingDatabase, isDatabaseBuilding } from '../utils/engine';
import { SitesUnavailable } from '../components/services/SitesUnavailable';
import { AddServiceButton, EmptyServices } from '../components/services/v2/AddService';
import { AddServiceDialog } from '../components/services/v2/add/AddServiceDialog';
import { UnavailableNotice } from '../components/services/v2/add/UnavailableNotice';
import { useOpenAddKind } from '../components/services/v2/add/useOpenAddKind';
import { addSearch, parseAddState, unavailableReason, type AddKind } from '../components/services/v2/add/addModel';
import { NotOffered } from '../components/services/v2/NotOffered';
import { PausedByDeletionNotice } from '../components/services/v2/PausedByDeletionNotice';
import { ServicePanel } from '../components/services/v2/ServicePanel';
import { ServicesLoading } from '../components/services/v2/ServiceList';
import { ServicesCanvas } from '../components/services/v2/ServicesCanvas';
import { ServiceRail } from '../components/services/v2/ServiceRail';
import { panelSearch, parsePanelState, serviceKey, type ServiceRef } from '../components/services/v2/panelState';
import { hasService, isEmptyProject, useProjectServices } from '../components/services/v2/useProjectServices';
import { ErrorState } from '../components/ui/v2/ErrorState';
import { PAGE_TITLE_CLASS } from '../components/ui/v2/pageStyles';
import { useLeavesAlone } from '../api/projectDatabases';
import { scheduledForDeletion } from '../utils/deletionNotice';
import { isRestoreInterrupted } from '../utils/restoreState';
import { serverErrorStatus } from '../utils/serverError';

// Its services are refused while it waits, so the tab says why and where the deletion is cancelled.
function DeletionNotice({ projectId, dueAt, unlisted }: { readonly projectId: string; readonly dueAt?: string; readonly unlisted: boolean }) {
  const alone = useLeavesAlone(projectId);
  return (
    <output data-testid="services-deletion-scheduled" className="mx-5 mt-3 block rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-secondary">
      {scheduledForDeletion(dueAt, alone)} An org owner can cancel it.{' '}
      {unlisted && 'Its apps and other services are not listed while it waits. '}
      <Link to={`/project/${projectId}/settings`} className="text-accent-primary-hover underline">Cancel the deletion in Settings</Link>
    </output>
  );
}

// The project's Services tab: a card per service on the left, the
// selected service's panel beside it, stacked under the cards on a phone. The
// selection is in the URL, so it can be linked to and the back button works.
export function ProjectServicesPage() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const services = useProjectServices(projectId);
  const queryClient = useQueryClient();
  const { service, tab } = useMemo(() => parsePanelState(params), [params]);
  const add = useMemo(() => parseAddState(params), [params]);
  useLoadPartsWhenIdle(!services.loading && !services.error);

  const to = useCallback(
    (next: ServiceRef | null, nextTab?: string): To => ({ search: panelSearch(params, next, nextTab).toString() }),
    [params],
  );
  const changeAdd = useCallback(
    (kind: AddKind, step: 1 | 2) => navigate({ search: addSearch(params, kind, step).toString() }, { replace: step === 2 || kind === add.kind }),
    [params, navigate, add.kind],
  );
  const closeAdd = useCallback(() => navigate({ search: addSearch(params, null, 1).toString() }), [params, navigate]);
  const created = useCallback(
    (ref: ServiceRef | null) => navigate({ search: panelSearch(addSearch(params, null, 1), ref).toString() }, { replace: true }),
    [params, navigate],
  );
  const dialogKind = useOpenAddKind(add.kind, services);
  const open = service && !services.loading && hasService(services, service) ? service : null;
  // A project waiting to be deleted lists nothing, so a missing service is not known to be gone.
  // Nor is the database that is still being added.
  const onItsWay = service?.kind === 'database' && isAddingDatabase(services.project);
  const gone = service !== null && !services.loading && open === null && !onItsWay && services.project?.status !== 'PENDING_DELETION';

  if (services.error && !services.project) {
    return (
      <div className="px-5 py-16">
        <ErrorState title={apiErrorMessage(services.error, 'Could not load the project')} onRetry={() => { void queryClient.invalidateQueries(); }}>
          Nothing was changed. Try again, and if it keeps failing contact support.
        </ErrorState>
      </div>
    );
  }
  if (services.loading && !services.project) return <ServicesLoading />;

  // While a restore is interrupted the database reads answer 409 "being restored"; the notice above says what is true.
  const refusedByRestore = services.project !== undefined && isRestoreInterrupted(services.project) && serverErrorStatus(services.error) === 409;
  const leaving = services.project?.status === 'PENDING_DELETION';
  const refusedByDeletion = leaving && serverErrorStatus(services.error) === 409;
  const failed = services.error != null && !refusedByRestore && !refusedByDeletion;
  const dialog = dialogKind && (
    <AddServiceDialog projectId={projectId} services={services} kind={dialogKind} step={add.step} onChange={changeAdd} onClose={closeAdd} onCreated={created} />
  );
  const reason = add.kind && !dialogKind ? unavailableReason(add.kind, services) : null;
  const notice = (
    <>
      {isAddingDatabase(services.project) && <DatabaseBeingAdded />}
      {isDatabaseBuilding(services.project) && !services.project?.noDatabase && <DatabasePasswordNote className="px-5 pt-3" />}
      {leaving && <DeletionNotice projectId={projectId} dueAt={services.project?.deletionDueAt} unlisted={refusedByDeletion} />}
      {services.project?.status === 'ACTIVE' && <PausedByDeletionNotice projectId={projectId} />}
      {reason && <UnavailableNotice reason={reason} onDismiss={closeAdd} />}
    </>
  );
  const empty = (
    <>
      {notice}
      <EmptyServices services={services} />
      <div className="mx-auto max-w-2xl space-y-1 text-center">
        {!services.sitesOn && <SitesUnavailable projectId={projectId} />}
        <NotOffered appHosting={services.appHosting} storage={services.storageOffered} />
      </div>
    </>
  );

  const pick = (next: ServiceRef) => to(next);
  const filled = (
    <div className="flex min-h-full flex-col md:h-full md:min-h-0" data-testid="project-services">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border-primary px-5 py-3">
        <div>
          <h1 className={PAGE_TITLE_CLASS}>{services.project?.projectName || projectId}</h1>
          <p className="text-sm text-text-tertiary">The services in this project. Each one runs and reports on its own.</p>
        </div>
        <AddServiceButton services={services} />
      </div>
      {notice}
      {(failed || gone) && (
        <div className="space-y-2 px-5 pt-3">
          {failed && <p role="alert" className="text-sm text-bad-text">{apiErrorMessage(services.error, 'Some services could not be loaded')}</p>}
          {gone && <output className="block rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-secondary">That service is not in this project, so there is nothing to open.</output>}
        </div>
      )}
      {open ? (
        <div className="flex flex-1 flex-col md:min-h-0 md:flex-row">
          <ServiceRail projectId={projectId} services={services} selected={open} to={pick} />
          <ServicePanel
            key={serviceKey(open)}
            projectId={projectId}
            service={open}
            tab={tab}
            database={services.database}
            onTab={(key) => navigate(to(open, key))}
            onClose={() => navigate(to(null))}
          />
        </div>
      ) : (
        <ServicesCanvas projectId={projectId} services={services} to={pick} />
      )}
      <div className="px-5">
        {!services.sitesOn && <SitesUnavailable projectId={projectId} />}
        <NotOffered appHosting={services.appHosting} storage={services.storageOffered} />
      </div>
    </div>
  );
  // The dialog keeps one place in the tree: the project stops being empty while it is still working.
  return (
    <>
      {isEmptyProject(services) ? empty : filled}
      {dialog}
    </>
  );
}

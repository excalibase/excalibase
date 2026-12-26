import { Link, useNavigate, useParams } from 'react-router-dom';
import { APPS_STAGE } from '../utils/stage';
import {
  apiErrorMessage,
  useApp,
  useCreateApp,
  useUpdateApp,
  type App,
  PartialSaveError,
  type AppSubmission,
} from '../api/apps';
import { isTrustRequired } from '../api/trust';
import { VerifyAccountCard } from '../components/trust/VerifyAccountCard';
import { useDatabaseChoicesOf, type DatabaseChoices } from '../api/projectDatabases';
import { useInstance } from '../hooks/useProvisioning';
import { isMySQLProject } from '../utils/engine';
import { AppForm } from '../components/containers/AppForm';
import { ContainersHeader, HostingGate, Spinner } from '../components/containers/ContainerBits';
import { ReadFailed } from '../components/containers/ReadFailed';
import type { TierType } from '../types';
import { toast } from '../utils/toast';
import { RoleGate } from '../components/shared/RoleGate';

interface FormProps {
  readonly headless?: boolean;
  readonly projectId: string;
  readonly tier?: TierType;
  readonly databaseName?: string;
  // Every database of the project, by name, when it has several (EXC-946).
  readonly choices?: DatabaseChoices;
  readonly mysql?: boolean;
}

function CreateForm({ projectId, tier, databaseName, choices, mysql, headless }: FormProps) {
  const navigate = useNavigate();
  const create = useCreateApp(projectId);
  const submit = (submission: AppSubmission) =>
    create.mutate(submission, {
      onSuccess: (app) => navigate(`/project/${projectId}/containers/${app.id}`),
      onError: (err) => {
        // The container exists now; creating it again would be refused, so
        // the missing secret is entered on its edit page instead.
        if (err instanceof PartialSaveError) {
          toast.error(err.message);
          navigate(`/project/${projectId}/containers/${err.app.id}/edit`);
        }
      },
    });

  return (
    <>
      {!headless && <ContainersHeader title="New container" subtitle={NEW_CONTAINER_NOTE} mark={APPS_STAGE} />}
      {isTrustRequired(create.error) && <div className="mb-4"><VerifyAccountCard /></div>}
      <AppForm
        registryCredentialsHref={`/project/${projectId}/containers#registry-credentials`}
        tier={tier}
        databaseName={databaseName}
        databases={choices?.refs}
        sharedNames={choices?.shared}
        mysql={mysql}
        submitLabel="Create container"
        submitting={create.isPending}
        serverError={
          create.error
            ? apiErrorMessage(create.error, 'The container could not be created')
            : undefined
        }
        onSubmit={submit}
        onCancel={() => navigate(`/project/${projectId}/containers`)}
      />
    </>
  );
}

function EditForm({ projectId, app, databaseName, choices, mysql }: FormProps & { readonly app: App }) {
  const navigate = useNavigate();
  const update = useUpdateApp(projectId, app.id);
  const detailPath = `/project/${projectId}/containers/${app.id}`;
  const submit = (submission: AppSubmission) =>
    update.mutate(
      { ...submission, version: app.version },
      { onSuccess: () => navigate(detailPath) },
    );

  return (
    <>
      <ContainersHeader
        title={`Edit ${app.name}`}
        mark={APPS_STAGE}
        subtitle="Changes take effect on the next deploy."
      />
      <AppForm
        registryCredentialsHref={`/project/${projectId}/containers#registry-credentials`}
        tier={app.tier}
        databaseName={databaseName}
        databases={choices?.refs}
        sharedNames={choices?.shared}
        mysql={mysql}
        initial={app}
        submitLabel="Save changes"
        submitting={update.isPending}
        serverError={
          update.error ? apiErrorMessage(update.error, 'The changes could not be saved') : undefined
        }
        onSubmit={submit}
        onCancel={() => navigate(detailPath)}
      />
    </>
  );
}

function EditLoader({ projectId, appId, databaseName, choices, mysql }: FormProps & { readonly appId: string }) {
  const { data: app, isLoading, error, refetch } = useApp(projectId, appId);
  if (isLoading) return <Spinner />;
  if (error || !app) return <ReadFailed what="This container" error={error} onRetry={() => { void refetch(); }} />;
  return <EditForm projectId={projectId} app={app} databaseName={databaseName} choices={choices} mysql={mysql} />;
}

export const NEW_CONTAINER_NOTE = 'An image, the port it listens on, and any variables it needs.';

// headless: Studio v2 puts its own page heading above the create form.
export function ContainerFormPage({ headless = false }: { readonly headless?: boolean } = {}) {
  const { projectId = '', appId } = useParams<{ projectId: string; appId?: string }>();
  const { data: instance } = useInstance(projectId);
  const choices = useDatabaseChoicesOf(projectId);
  const databaseName = choices?.own || instance?.databaseName || undefined;
  const mysql = isMySQLProject(instance);

  return (
    <div data-testid="container-form-page">
      <Link
        to={`/project/${projectId}/containers`}
        className="text-xs text-text-tertiary hover:text-accent-primary-hover"
      >
        ← Containers
      </Link>
      <div className="mt-3">
        <HostingGate>
          <RoleGate projectId={projectId} need="developer" what="changing containers" className="block">
            {appId ? (
              <EditLoader projectId={projectId} appId={appId} databaseName={databaseName} choices={choices} mysql={mysql} />
            ) : (
              <CreateForm projectId={projectId} tier={instance?.tier} databaseName={databaseName} choices={choices} mysql={mysql} headless={headless} />
            )}
          </RoleGate>
        </HostingGate>
      </div>
    </div>
  );
}

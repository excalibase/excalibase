import { useState } from 'react';
import { Link, useParams, useSearchParams } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { Alert, PageHeader } from '../components/ui/v2/PageParts';
import { ErrorState } from '../components/ui/v2/ErrorState';
import { LoadingRows } from '../components/project/v2/ProjectPage';
import { useHoldSecret } from '../hooks/useHoldSecret';
import { serverErrorMessage } from '../utils/serverError';
import { PlanBudgetLeft } from '../components/PlanBudgetLeft';
import { PostgresVersionPicker } from '../components/PostgresVersionPicker';
import { MySQLVersionPicker } from '../components/MySQLVersionPicker';
import { ProjectPasswordPanel } from '../components/ProjectPasswordPanel';
import { ToneBadge } from '../components/containers/ContainerBits';
import { BetaMark } from '../components/ui/v2/BetaMark';
import { DatabasePasswordNote } from '../components/DatabaseBeingAdded';
import { APPS_STAGE, FUNCTIONS_STAGE, MYSQL_STAGE, type Stage } from '../utils/stage';
import { apiErrorMessage } from '../api/apps';
import { usePostgresCatalog } from '../api/postgresCatalog';
import { serviceStatusLabel } from '../components/services/serviceStatus';
import { isLeaving, useContainerDatabases, type ProjectDatabase } from '../api/projectDatabases';
import { useMySQLCatalog } from '../api/mysqlCatalog';
import { useMySQLOffered, useSingleHost } from '../hooks/useDeploymentMode';
import {
  useAddContainerDatabase,
  useProjectContainer,
  PROVISIONING,
  type ContainerService,
  type ProjectContainer,
} from '../api/projectContainers';
import { useMemberOrgs } from '../hooks/useMemberOrgs';
import { useContainerAdmin } from '../hooks/useProjectRole';
import { plainAddFailure } from '../utils/provisionFailure';
import type { Tone } from '../components/containers/appCopy';
import type { DatabaseSettings } from '../types';
import { READ_CHANGED_NOTHING } from '../components/containers/ReadFailed';

const DATABASE = 'database';
const KIND_LABELS: Record<string, string> = {
  [DATABASE]: 'Database',
  app: 'App',
  site: 'Site',
  storage: 'Storage',
  functions: 'Functions',
};
const STATUS_TONES: Record<string, Tone> = {
  ACTIVE: 'success',
  RUNNING: 'success',
  PROVISIONING: 'progress',
  FAILED: 'error',
  DOWN: 'error',
};
// The entry of a project that has no database: it locates the project and is not a service.
const NO_DATABASE = 'NO_DATABASE';
export const ADD_DENIED = 'Only an owner or admin can add a database.';

const kindLabel = (kind: string): string => KIND_LABELS[kind] ?? kind;
const KIND_STAGES: Readonly<Record<string, Stage>> = { app: APPS_STAGE.stage, functions: FUNCTIONS_STAGE.stage };
const databasesFirst = (services: readonly ContainerService[]): ContainerService[] =>
  [...services].sort((a, b) => Number(b.kind === DATABASE) - Number(a.kind === DATABASE));

interface ServiceRowProps {
  readonly service: ContainerService;
  // The database's own name and the apps that read it, with more than one database per project on.
  readonly database?: ProjectDatabase;
  readonly readers?: readonly string[];
  // True when the project's apps list was refused or failed, so "Reading apps..." would never end.
  readonly readersFailed?: boolean;
}

const readersText = (readers?: readonly string[], failed?: boolean): string => {
  if (!readers) return failed ? 'Apps could not be read' : 'Reading apps...';
  return readers.length === 0 ? 'No app reads it yet' : `Read by ${readers.join(', ')}`;
};

function DatabaseReaders({
  database,
  readers,
  readersFailed,
}: {
  readonly database: ProjectDatabase;
  readonly readers?: readonly string[];
  readonly readersFailed?: boolean;
}) {
  return (
    <p data-testid={`database-apps-${database.id}`} className="mt-1 text-xs text-text-tertiary">
      <span className="font-mono">{database.databaseName || 'starting'}</span>
      {' · '}
      {readersText(readers, readersFailed)}
    </p>
  );
}

function databaseOf(
  usage: ReturnType<typeof useContainerDatabases>,
  service: ContainerService,
): Pick<ServiceRowProps, 'database' | 'readers' | 'readersFailed'> {
  const database = usage.databases.find((candidate) => candidate.id === service.id);
  return { database, readers: database ? usage.appsReading(database.ref) : undefined, readersFailed: usage.appsError };
}

function ServiceRow({ service, database, readers, readersFailed }: ServiceRowProps) {
  const name =
    service.kind === DATABASE ? (
      <Link
        to={`/project/${service.id}`}
        className="font-medium text-accent-primary-hover hover:underline"
      >
        {service.name}
      </Link>
    ) : (
      <span className="font-medium text-text-primary">{service.name}</span>
    );
  return (
    <li
      data-testid="service-row"
      className="flex items-center justify-between gap-3 rounded-lg border border-border-primary bg-bg-secondary px-4 py-3"
    >
      <span className="min-w-0">
        <span className="flex items-center gap-3">
          <span className="text-xs uppercase tracking-wide text-text-tertiary w-20">
            {kindLabel(service.kind)}
            {KIND_STAGES[service.kind] && <BetaMark stage={KIND_STAGES[service.kind]} />}
          </span>
          {name}
        </span>
        {database && <DatabaseReaders database={database} readers={readers} readersFailed={readersFailed} />}
      </span>
      <ToneBadge
        label={serviceStatusLabel(service.databaseState ?? service.status)}
        tone={STATUS_TONES[service.databaseState ?? service.status] ?? 'neutral'}
      />
    </li>
  );
}

function AddFailure({ container }: { readonly container: ProjectContainer }) {
  const failure = container.addFailure;
  if (!failure) return null;
  return (
    <Alert testId="add-failure">
      The last database could not be added.{' '}
      {failure.message || plainAddFailure(undefined, failure.kind)}
    </Alert>
  );
}

interface AddFormProps {
  readonly containerId: string;
  readonly orgId: string;
  // The project already holds a database, so this one would be its second (or later).
  readonly holdsDatabase: boolean;
  readonly onIssued: (databaseId: string, password: string) => void;
  readonly onCancel: () => void;
}

type Engine = 'POSTGRESQL' | 'MYSQL';
const ENGINES: readonly { engine: Engine; label: string }[] = [
  { engine: 'POSTGRESQL', label: 'PostgreSQL' },
  { engine: 'MYSQL', label: 'MySQL' },
];
const tileClass = (selected: boolean): string =>
  selected
    ? 'border-accent-primary bg-bg-tertiary'
    : 'border-border-primary bg-bg-secondary hover:border-border-secondary';

function AddDatabaseForm({ containerId, orgId, holdsDatabase, onIssued, onCancel }: AddFormProps) {
  const catalog = usePostgresCatalog();
  const add = useAddContainerDatabase(containerId);
  // The owner password comes back once: held from the click, while the request is out.
  useHoldSecret('db-password', add.isPending);
  const mysqlOffered = useMySQLOffered();
  const mysqlCatalog = useMySQLCatalog(mysqlOffered);
  const [engine, setEngine] = useState<Engine>('POSTGRESQL');
  const [version, setVersion] = useState('');
  const [chosenMysqlVersion, setChosenMysqlVersion] = useState('');
  const mysqlVersion = chosenMysqlVersion || (mysqlCatalog.data?.defaultVersion ?? '');
  const [documentDb, setDocumentDb] = useState(false);
  const isMySQL = engine === 'MYSQL';
  const singleHost = useSingleHost();

  // Beside another database, this one is told apart by its name (EXC-946).
  const [databaseName, setDatabaseName] = useState('');
  const needsName = holdsDatabase;
  const name = needsName ? { projectName: databaseName.trim() } : {};

  const settings = (): DatabaseSettings =>
    isMySQL
      ? { databaseType: 'MYSQL', mysqlVersion, ...name }
      : { databaseType: 'POSTGRESQL', postgresVersion: version, documentDb, ...name };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    const result = await add.mutateAsync(settings());
    if (result.password) onIssued(result.projectId, result.password);
    else onCancel();
  };

  return (
    <form
      onSubmit={(event) => void submit(event).catch(() => undefined)}
      className="space-y-4"
      data-testid="add-database-form"
    >
      <div className="grid grid-cols-2 gap-3">
        {ENGINES.filter(({ engine: option }) => option !== 'MYSQL' || mysqlOffered).map(({ engine: option, label }) => (
          <button
            key={option}
            type="button"
            onClick={() => setEngine(option)}
            aria-pressed={engine === option}
            data-testid={`add-engine-${option}`}
            className={`rounded-lg border-2 p-3 text-left text-sm font-semibold text-text-primary ${tileClass(engine === option)}`}
          >
            {label}
            {option === 'MYSQL' && <>{' '}<BetaMark stage={MYSQL_STAGE.stage} /></>}
          </button>
        ))}
      </div>
      {isMySQL && <output className="block text-xs text-text-secondary">{MYSQL_STAGE.note}</output>}
      {isMySQL ? (
        <MySQLVersionPicker
          catalog={mysqlCatalog.data}
          isLoading={mysqlCatalog.isLoading}
          error={mysqlCatalog.error}
          version={mysqlVersion}
          onVersionChange={setChosenMysqlVersion}
        />
      ) : (
        <PostgresVersionPicker
          catalog={catalog.data}
          isLoading={catalog.isLoading}
          error={catalog.error}
          version={version}
          onVersionChange={setVersion}
          documentDb={documentDb}
          onDocumentDbChange={setDocumentDb}
        />
      )}
      {needsName && (
        <label className="block space-y-1 text-sm text-text-secondary">
          Database name{' '}
          <input
            data-testid="add-database-name"
            value={databaseName}
            onChange={(event) => setDatabaseName(event.target.value)}
            maxLength={63}
            placeholder="e.g. ledger"
            className="inp w-full py-2"
          />
          <span className="block text-xs text-text-tertiary">
            Tells this database from the others in the project; it must be new here.
          </span>
        </label>
      )}
      {singleHost && holdsDatabase && (
        <p
          role="note"
          data-testid="single-host-gap"
          className="rounded-lg border border-warn-border bg-warn-surface px-3 py-2 text-xs text-warn-text"
        >
          On a single host the databases of one project share one network, so this database can open
          a connection to the project&apos;s other databases and to its apps (each still needs its
          own login). Multi-server installs keep them apart.
        </p>
      )}
      <PlanBudgetLeft orgId={orgId} />
      {add.error != null && (
        <Alert>{apiErrorMessage(add.error, 'Could not add the database')}</Alert>
      )}
      <div className="flex gap-3">
        <button type="button" className="btn" onClick={onCancel}>
          Cancel
        </button>
        <button
          type="submit"
          className="pri"
          data-testid="add-database-submit"
          disabled={
            add.isPending ||
            !(isMySQL ? mysqlVersion : version) ||
            (needsName && databaseName.trim() === '')
          }
        >
          {add.isPending ? (
            <>
              <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" /> Adding...
            </>
          ) : (
            'Create database'
          )}
        </button>
      </div>
    </form>
  );
}

function ContainerBody({ containerId }: { readonly containerId: string }) {
  const { container, isLoading, error, refetch } = useProjectContainer(containerId);
  const orgs = useMemberOrgs();
  const usage = useContainerDatabases(container);
  const orgRole = orgs.orgs.find((org) => org.id === container?.orgId)?.role ?? null;
  const { allowed: mayAdd, isLoading: asking } = useContainerAdmin(container && !orgs.isLoading ? containerId : '', orgRole);
  // "Add a service" sends an admin here to add another database (EXC-1214), so the form is open on arrival.
  const [params] = useSearchParams();
  const [adding, setAdding] = useState(() => params.get('add') === 'database');
  // The password lives in this state only until the customer confirms they saved it.
  const [issued, setIssued] = useState<{ databaseId: string; password: string } | null>(null);
  useHoldSecret('db-password', issued !== null);

  if (isLoading || orgs.isLoading) return <LoadingRows label="Loading" />;
  if (error) {
    return (
      <ErrorState title="The project could not be loaded" onRetry={() => { void refetch(); }}>
        {serverErrorMessage(error, READ_CHANGED_NOTHING)}
      </ErrorState>
    );
  }
  if (!container) return <p className="rounded-lg border border-dashed border-border-secondary px-4 py-6 text-center text-sm text-text-secondary">This project was not found.</p>;

  if (issued) {
    return (
      <ProjectPasswordPanel
        projectId={issued.databaseId}
        password={issued.password}
        onDone={() => setIssued(null)}
      />
    );
  }
  const services = container.services.filter((service) => service.status !== NO_DATABASE);
  const withoutDatabase = container.services.length > services.length;
  return (
    <div className="space-y-4" data-testid="project-container-page">
      <Link to="/instances" className="text-sm text-text-secondary hover:text-accent-primary-hover">&larr; Projects</Link>
      <PageHeader
        title={container.name}
        description="The services in this project, databases first."
        actions={!(adding && mayAdd) && <button type="button" className="pri" disabled={!mayAdd} onClick={() => setAdding(true)}>Add database</button>}
      />
      {!mayAdd && !asking && <p className="text-xs text-text-tertiary">{ADD_DENIED}</p>}
      <AddFailure container={container} />
      {adding && mayAdd && (
        <AddDatabaseForm
          containerId={containerId}
          orgId={container.orgId}
          holdsDatabase={services.some(
            (service) => service.kind === 'database' && !isLeaving(service.status),
          )}
          onCancel={() => setAdding(false)}
          onIssued={(databaseId, password) => {
            setAdding(false);
            setIssued({ databaseId, password });
          }}
        />
      )}
      {/* usage leaves read replicas out */}
      {usage.databases.some((database) => database.status === PROVISIONING) && <DatabasePasswordNote />}
      {withoutDatabase && <p className="text-sm text-text-secondary">This project has no database.</p>}
      {services.length === 0 ? (
        <p className="rounded-lg border border-dashed border-border-secondary px-4 py-6 text-center text-sm text-text-secondary">This project has no services yet.</p>
      ) : (
        <ul className="space-y-2">
          {databasesFirst(services).map((service) => (
            <ServiceRow
              key={`${service.kind}-${service.id}`}
              service={service}
              {...databaseOf(usage, service)}
            />
          ))}
        </ul>
      )}
    </div>
  );
}

// A project container's page (EXC-943): its services, and adding a database.
export function ProjectContainerPage() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  return (
    <div className="mx-auto w-full max-w-3xl">
      <ContainerBody containerId={projectId} />
    </div>
  );
}

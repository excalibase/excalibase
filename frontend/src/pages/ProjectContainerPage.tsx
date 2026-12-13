import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { Database, Loader2 } from 'lucide-react';
import { FeatureGate } from '../components/FeatureGate';
import { Button } from '../components/Button';
import { PostgresVersionPicker } from '../components/PostgresVersionPicker';
import { MySQLVersionPicker } from '../components/MySQLVersionPicker';
import { ProjectPasswordPanel } from '../components/ProjectPasswordPanel';
import { ToneBadge } from '../components/containers/ContainerBits';
import { apiErrorMessage } from '../api/apps';
import { usePostgresCatalog } from '../api/postgresCatalog';
import { isLeaving, useContainerDatabases, type ProjectDatabase } from '../api/projectDatabases';
import { useMySQLCatalog } from '../api/mysqlCatalog';
import { useFeatureEnabled, useMySQLOffered, useSingleHost } from '../hooks/useDeploymentMode';
import {
  useAddContainerDatabase,
  useProjectContainer,
  type ContainerService,
  type ProjectContainer,
} from '../api/projectContainers';
import { useMemberOrgs } from '../hooks/useMemberOrgs';
import { plainProvisionFailure } from '../utils/provisionFailure';
import type { Tone } from '../components/containers/appCopy';
import type { DatabaseSettings } from '../types';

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
};
const ADMIN_ROLES = new Set(['owner', 'admin']);
export const ADD_DENIED = 'Only an owner or admin can add a database.';

const kindLabel = (kind: string): string => KIND_LABELS[kind] ?? kind;
const statusLabel = (status: string): string => status.charAt(0) + status.slice(1).toLowerCase();
const databasesFirst = (services: readonly ContainerService[]): ContainerService[] =>
  [...services].sort((a, b) => Number(b.kind === DATABASE) - Number(a.kind === DATABASE));

interface ServiceRowProps {
  readonly service: ContainerService;
  // The database's own name and the apps that read it, with more than one database per project on.
  readonly database?: ProjectDatabase;
  readonly readers?: readonly string[];
}

const readersText = (readers?: readonly string[]): string => {
  if (!readers) return 'Reading apps...';
  return readers.length === 0 ? 'No app reads it yet' : `Read by ${readers.join(', ')}`;
};

function DatabaseReaders({
  database,
  readers,
}: {
  readonly database: ProjectDatabase;
  readonly readers?: readonly string[];
}) {
  return (
    <p data-testid={`database-apps-${database.id}`} className="mt-1 text-xs text-text-tertiary">
      <span className="font-mono">{database.databaseName || 'starting'}</span>
      {' · '}
      {readersText(readers)}
    </p>
  );
}

function databaseOf(
  usage: ReturnType<typeof useContainerDatabases>,
  service: ContainerService,
): Pick<ServiceRowProps, 'database' | 'readers'> {
  const database = usage.databases.find((candidate) => candidate.id === service.id);
  return { database, readers: database ? usage.appsReading(database.databaseName) : undefined };
}

function ServiceRow({ service, database, readers }: ServiceRowProps) {
  const name =
    service.kind === DATABASE ? (
      <Link
        to={`/project/${service.id}`}
        className="font-medium text-accent-primary hover:underline"
      >
        {service.name}
      </Link>
    ) : (
      <span className="font-medium text-text-primary">{service.name}</span>
    );
  return (
    <li
      data-testid="service-row"
      className="flex items-center justify-between gap-3 rounded-lg border border-border-primary bg-surface-card px-4 py-3"
    >
      <span className="min-w-0">
        <span className="flex items-center gap-3">
          <span className="text-xs uppercase tracking-wide text-text-tertiary w-20">
            {kindLabel(service.kind)}
          </span>
          {name}
        </span>
        {database && <DatabaseReaders database={database} readers={readers} />}
      </span>
      <ToneBadge
        label={statusLabel(service.status)}
        tone={STATUS_TONES[service.status] ?? 'neutral'}
      />
    </li>
  );
}

function AddFailure({ container }: { readonly container: ProjectContainer }) {
  const failure = container.addFailure;
  if (!failure) return null;
  return (
    <p data-testid="add-failure" role="alert" className="text-sm text-red-400">
      The last database could not be added.{' '}
      {failure.message || plainProvisionFailure(undefined, failure.kind)}
    </p>
  );
}

interface AddFormProps {
  readonly containerId: string;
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
    ? 'border-purple-500 bg-purple-500/15'
    : 'border-border-primary bg-bg-tertiary hover:border-border-secondary';

function AddDatabaseForm({ containerId, holdsDatabase, onIssued, onCancel }: AddFormProps) {
  const catalog = usePostgresCatalog();
  const add = useAddContainerDatabase(containerId);
  const mysqlOffered = useMySQLOffered();
  const mysqlCatalog = useMySQLCatalog(mysqlOffered);
  const [engine, setEngine] = useState<Engine>('POSTGRESQL');
  const [version, setVersion] = useState('');
  const [chosenMysqlVersion, setChosenMysqlVersion] = useState('');
  const mysqlVersion = chosenMysqlVersion || (mysqlCatalog.data?.defaultVersion ?? '');
  const [documentDb, setDocumentDb] = useState(false);
  const isMySQL = engine === 'MYSQL';
  const singleHost = useSingleHost();
  const { enabled: multiDatabaseOn } = useFeatureEnabled('multidatabase');

  // Beside another database, this one is told apart by its name (EXC-946).
  const [databaseName, setDatabaseName] = useState('');
  const needsName = multiDatabaseOn && holdsDatabase;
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
            className={`p-3 rounded-xl border-2 text-left text-sm font-semibold text-text-primary transition-all ${tileClass(engine === option)}`}
          >
            {label}
          </button>
        ))}
      </div>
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
            className="w-full rounded-lg border border-border-primary bg-bg-tertiary px-3 py-2 text-text-primary"
          />
          <span className="block text-xs text-text-tertiary">
            Tells this database from the others in the project; it must be new here.
          </span>
        </label>
      )}
      {singleHost && multiDatabaseOn && holdsDatabase && (
        <p
          role="note"
          data-testid="single-host-gap"
          className="rounded-lg border border-amber-500/40 bg-amber-500/5 px-3 py-2 text-xs text-amber-300"
        >
          On a single host the databases of one project share one network, so this database can open
          a connection to the project&apos;s other databases and to its apps (each still needs its
          own login). Multi-server installs keep them apart.
        </p>
      )}
      {add.error != null && (
        <p role="alert" className="text-sm text-red-400 break-words">
          {apiErrorMessage(add.error, 'Could not add the database')}
        </p>
      )}
      <div className="flex gap-3">
        <Button type="button" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
        <Button
          type="submit"
          data-testid="add-database-submit"
          disabled={
            add.isPending ||
            !(isMySQL ? mysqlVersion : version) ||
            (needsName && databaseName.trim() === '')
          }
        >
          {add.isPending ? (
            <>
              <Loader2 className="w-4 h-4 mr-2 animate-spin inline" /> Adding...
            </>
          ) : (
            'Create database'
          )}
        </Button>
      </div>
    </form>
  );
}

function ContainerBody({ containerId }: { readonly containerId: string }) {
  const { container, isLoading, error } = useProjectContainer(containerId);
  const orgs = useMemberOrgs();
  const usage = useContainerDatabases(container);
  const [adding, setAdding] = useState(false);
  // The password lives in this state only until the customer confirms they saved it.
  const [issued, setIssued] = useState<{ databaseId: string; password: string } | null>(null);

  if (isLoading || orgs.isLoading)
    return <Loader2 className="mx-auto my-12 w-5 h-5 animate-spin text-text-tertiary" />;
  if (error)
    return (
      <p role="alert" className="text-sm text-red-400">
        {apiErrorMessage(error, 'Could not load the project')}
      </p>
    );
  if (!container) return <p className="text-sm text-text-secondary">This project was not found.</p>;

  const role = orgs.orgs.find((org) => org.id === container.orgId)?.role ?? '';
  const mayAdd = ADMIN_ROLES.has(role);

  if (issued) {
    return (
      <ProjectPasswordPanel
        projectId={issued.databaseId}
        password={issued.password}
        onDone={() => setIssued(null)}
      />
    );
  }
  return (
    <div className="space-y-4" data-testid="project-container-page">
      <Link to="/instances" className="text-sm text-text-secondary hover:text-text-primary">&larr; Projects</Link>
      <div className="flex items-center justify-between gap-3">
        <div>
          <h2 className="text-xl font-bold text-text-primary">{container.name}</h2>
          <p className="text-sm text-text-tertiary">
            The services in this project, databases first.
          </p>
        </div>
        {!adding && (
          <Button type="button" disabled={!mayAdd} onClick={() => setAdding(true)}>
            <Database className="w-4 h-4 mr-2 inline" /> Add database
          </Button>
        )}
      </div>
      {!mayAdd && <p className="text-xs text-text-tertiary">{ADD_DENIED}</p>}
      <AddFailure container={container} />
      {adding && mayAdd && (
        <AddDatabaseForm
          containerId={containerId}
          holdsDatabase={container.services.some(
            (service) => service.kind === 'database' && !isLeaving(service.status),
          )}
          onCancel={() => setAdding(false)}
          onIssued={(databaseId, password) => {
            setAdding(false);
            setIssued({ databaseId, password });
          }}
        />
      )}
      {container.services.length === 0 ? (
        <p className="text-sm text-text-secondary">This project has no services yet.</p>
      ) : (
        <ul className="space-y-2">
          {databasesFirst(container.services).map((service) => (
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

// A project container's page (EXC-943): its services, and adding a database. Behind projectcontainers.
export function ProjectContainerPage() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  return (
    <FeatureGate feature="projectcontainers">
      <div className="mx-auto max-w-3xl">
        <ContainerBody containerId={projectId} />
      </div>
    </FeatureGate>
  );
}

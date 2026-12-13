import { useState, useEffect } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useProvisionDatabase } from '../hooks/useProvisioning';
import { DatabaseType } from '../types';
import { Button } from '../components/Button';
import { Box, Database, Loader2, Server, Cloud } from 'lucide-react';
import { listMyOrgs, type Org } from '../api/orgs';
import { useTiers, type TierConfig } from '../api/tiers';
import { usePostgresCatalog, findMajor, type PostgresMajor } from '../api/postgresCatalog';
import { PostgresVersionPicker } from '../components/PostgresVersionPicker';
import { MySQLVersionPicker } from '../components/MySQLVersionPicker';
import { useMySQLCatalog } from '../api/mysqlCatalog';
import { useFeatureEnabled, useMySQLOffered, useOrgLifecycle, useServerlessOffered, useSingleHost } from '../hooks/useDeploymentMode';
import type { DatabaseSettings } from '../types';
import { DOCUMENTDB_LABEL } from '../utils/engine';
import { serverErrorMessage } from '../utils/serverError';
import { PlanBudgetLeft } from '../components/PlanBudgetLeft';
import { passwordProblem } from '../utils/databasePassword';
import { DatabasePasswordField } from '../components/DatabasePasswordField';
import { ProjectPasswordPanel } from '../components/ProjectPasswordPanel';
import { ServerlessChoice } from '../components/ServerlessChoice';

type DeployMode = 'k8s' | 'docker';

function optionTileClass(disabled: boolean | undefined, selected: boolean): string {
  if (disabled) return 'border-border-primary bg-bg-secondary opacity-50 cursor-not-allowed';
  if (selected) return 'border-accent-primary bg-accent-primary/10';
  return 'border-border-primary bg-bg-tertiary hover:border-border-secondary';
}

const DEPLOY_MODES = [
  { mode: 'k8s' as DeployMode, icon: Cloud, label: 'Managed', desc: 'Runs on the platform' },
  { mode: 'docker' as DeployMode, icon: Server, label: 'Docker', desc: 'Docker container (coming soon)', disabled: true },
];

// The engine card is a Studio choice, not a wire type: DOCUMENTDB creates a
// PostgreSQL project with documentDb set — the same request the PostgreSQL
// card's tick box sends. NONE creates the project without a database
// (EXC-426); one can be added from the project overview later.
type Engine = 'POSTGRESQL' | 'DOCUMENTDB' | 'MYSQL' | 'NONE';

const ENGINES: readonly { engine: Engine; icon: string; label: string; desc: string; disabled: boolean }[] = [
  { engine: 'POSTGRESQL', icon: '🐘', label: 'PostgreSQL',      desc: 'Managed Postgres',                    disabled: false },
  { engine: 'DOCUMENTDB', icon: '🍃', label: DOCUMENTDB_LABEL, desc: 'MongoDB wire protocol on PostgreSQL', disabled: false },
  { engine: 'MYSQL',      icon: '🐬', label: 'MySQL',           desc: 'MySQL 8.4, TLS required',            disabled: false },
  { engine: 'NONE',       icon: '📦', label: 'No database',     desc: 'Containers, functions and storage',  disabled: false },
];

// The server's project name rule (validateProjectIdentity): required, at most
// 100 characters once trimmed.
const PROJECT_NAME_MAX = 100;
const CREATE_ORG_PATH = '/orgs?new=1';

// What a person with no organization does next: create one where that is offered, else wait for an invite.
function NoOrgNextStep({ canCreate }: { readonly canCreate: boolean }) {
  if (!canCreate) return <>Ask your admin to invite you to the organization of this install, then come back here.</>;
  return <><Link to={CREATE_ORG_PATH} className={linkClass}>Create an organization</Link>, then come back here.</>;
}

function NoOrgRequired({ canCreate }: { readonly canCreate: boolean }) {
  if (!canCreate) return <>An organization is required. Ask your admin to invite you to one.</>;
  return <>An organization is required. <Link to={CREATE_ORG_PATH} className={linkClass}>Create an organization</Link> first.</>;
}

interface FormFields {
  projectName: string;
  orgId: string;
  postgresVersion: string;
  needsVersion: boolean;
  engineLabel: string;
}

type FieldErrors = Partial<Record<'projectName' | 'orgId' | 'postgresVersion', string>>;

function validateFields({ projectName, orgId, postgresVersion, needsVersion, engineLabel }: FormFields): FieldErrors {
  const errors: FieldErrors = {};
  const name = projectName.trim();
  if (!name) errors.projectName = 'Enter a project name.';
  else if (name.length > PROJECT_NAME_MAX) errors.projectName = `Project name must be ${PROJECT_NAME_MAX} characters or fewer.`;
  if (!orgId) errors.orgId = 'Choose an organization for the project.';
  if (needsVersion && !postgresVersion) errors.postgresVersion = `Choose a ${engineLabel} version.`;
  return errors;
}

const fieldErrorClass = 'text-xs text-color-error mt-1';
const linkClass = 'text-accent-primary hover:underline font-medium';

const COPY_MEANING: Record<number, string> = {
  1: 'one copy, no standby',
  2: 'one standby with automatic failover',
  3: 'two standbys, no acknowledged write lost on failover',
};

// CopiesChoice picks how many copies the database runs; MySQL runs one or three.
function CopiesChoice({ engine, max, value, onChange }: { readonly engine: Engine; readonly max: number; readonly value: number; readonly onChange: (copies: number) => void }) {
  const options = Array.from({ length: max }, (_, index) => index + 1).filter((count) => engine !== 'MYSQL' || count % 2 === 1);
  return (
    <label className="block mt-3 text-xs text-text-secondary">
      <span>Copies</span>
      <select
        data-testid="provision-copies"
        value={value}
        onChange={(event) => onChange(Number(event.target.value))}
        className="ml-2 px-2 py-1 rounded border border-border-primary bg-surface-primary text-text-primary"
      >
        {options.map((count) => (<option key={count} value={count}>{count}</option>))}
      </select>
      <span className="block mt-1 text-text-tertiary">{COPY_MEANING[value]}. Each copy runs on its own machine and counts against the plan.</span>
    </label>
  );
}

function tierLabel(tier: string): string {
  return tier.charAt(0) + tier.slice(1).toLowerCase();
}

// MySQL runs on at least 1Gi (the server raises a smaller plan).
const MYSQL_MIN_MEMORY = '1Gi';

function belowOneGi(memory: string): boolean {
  const mebibytes = /^(\d+)Mi$/.exec(memory);
  return mebibytes !== null && Number(mebibytes[1]) < 1024;
}

function tierFeatures(tc: TierConfig, mysql: boolean): string[] {
  const memory = mysql && belowOneGi(tc.memory) ? MYSQL_MIN_MEMORY : tc.memory;
  return [
    tc.instances === 1 ? '1 instance' : `${tc.instances} instances`,
    `${tc.storageSize} storage`,
    `${memory} RAM`,
    `${tc.cpu} vCPU`,
    ...(tc.backupEnabled ? ['Backups'] : []),
  ];
}

export function ProvisionPage() {
  const navigate = useNavigate();
  const provision = useProvisionDatabase();

  const [orgs, setOrgs] = useState<Org[]>([]);
  const [orgsLoaded, setOrgsLoaded] = useState(false);
  const [orgsError, setOrgsError] = useState('');
  // Errors show once the user has tried to create, and clear as fields are fixed.
  const [attempted, setAttempted] = useState(false);
  const [deployMode, setDeployMode] = useState<DeployMode>('k8s');
  const [projectName, setProjectName] = useState('');
  const [orgId, setOrgId] = useState('');
  const [engine, setEngine] = useState<Engine>('POSTGRESQL');
  // No default major, on purpose: see PostgresVersionPicker.
  const [postgresVersion, setPostgresVersion] = useState('');
  const [documentDb, setDocumentDb] = useState(false);
  const [mysqlVersion, setMysqlVersion] = useState('');
  const mysqlOffered = useMySQLOffered();
  const mysqlCatalog = useMySQLCatalog(mysqlOffered);
  // The plan budget charges every copy in full, so it makes copies the database's own choice too (EXC-901).
  const { enabled: haOn } = useFeatureEnabled('dbha');
  const { enabled: budgetOn } = useFeatureEnabled('planbudget');
  const copiesOn = haOn || budgetOn;
  const serverlessOn = useServerlessOffered();
  const singleHost = useSingleHost();
  const [copies, setCopies] = useState(1);
  // Untouched, the plan decides: Free starts serverless, a paid plan always-on (EXC-996).
  const [serverlessChoice, setServerlessChoice] = useState<boolean | null>(null);
  const [password, setPassword] = useState('');
  // The one-time password, held here only until the customer has saved it.
  const [issued, setIssued] = useState<{ projectId: string; password: string } | null>(null);

  const catalog = usePostgresCatalog();
  // Where no major offers DocumentDB (the installation does not run it), the
  // card is closed with the catalogue's reason rather than left to a 409.
  const documentDbClosed = catalog.data && !catalog.data.majors.some((entry) => entry.documentDb)
    ? catalog.data.majors[0]?.documentDbUnavailableReason ?? 'DocumentDB is not available on this platform.'
    : null;
  const engines = ENGINES.filter(({ engine: option }) => option !== 'MYSQL' || mysqlOffered).map((card) => {
    if (card.engine === 'DOCUMENTDB' && documentDbClosed) return { ...card, desc: documentDbClosed, disabled: true };
    return card;
  });

  // A major that cannot carry DocumentDB clears the choice instead of leaving
  // it set and invisible, so what the form shows is what it will send.
  const chooseVersion = (version: string) => {
    setPostgresVersion(version);
    const entry: PostgresMajor | undefined = findMajor(catalog.data, version);
    if (!entry?.documentDb) setDocumentDb(false);
  };

  // Switching engine never carries a hidden choice across: DocumentDB starts
  // off on the PostgreSQL card, and a major that cannot carry DocumentDB is
  // dropped on the DocumentDB card.
  const chooseEngine = (next: Engine) => {
    setEngine(next);
    setCopies(1);
    setDocumentDb(false);
    if (next === 'DOCUMENTDB' && !findMajor(catalog.data, postgresVersion)?.documentDb) setPostgresVersion('');
    if (next === 'MYSQL' && !mysqlVersion) setMysqlVersion(mysqlCatalog.data?.defaultVersion ?? '');
  };
  const isDocumentDbEngine = engine === 'DOCUMENTDB';
  const isMySQL = engine === 'MYSQL';
  const withoutDatabase = engine === 'NONE';
  const chosenVersion = isMySQL ? mysqlVersion : postgresVersion;
  const typedPassword = !withoutDatabase ? password : '';
  const passwordError = attempted ? passwordProblem(typedPassword) ?? undefined : undefined;
  const chosenPassword = typedPassword ? { password: typedPassword } : {};
  // The organisation's plan decides the project's tier; the form only shows it.
  const { data: tierConfigs } = useTiers();
  const selectedOrg = orgs.find((org) => org.id === orgId);
  const planConfig = tierConfigs?.find((tc) => tc.tier === selectedOrg?.tier);

  // One copy is the default and is not sent; more are an explicit choice the plan allows (EXC-952).
  const copiesOffered = copiesOn && !singleHost && !withoutDatabase ? (planConfig?.maxCopies ?? 1) : 1;
  const chosenCopies = copies > 1 && copies <= copiesOffered ? { copies } : {};
  // Serverless is for a one-copy PostgreSQL database on Kubernetes, where the platform runs the warm pool.
  const serverlessOffered = serverlessOn && !singleHost && engine === 'POSTGRESQL' && !documentDb && !('copies' in chosenCopies);
  const serverless = serverlessChoice ?? selectedOrg?.tier === 'FREE';
  // Sent only when the user picked one; untouched, the server applies the plan's default.
  const chosenServerless = serverlessOffered && serverlessChoice !== null ? { serverless: serverlessChoice } : {};
  const databaseSettings = (): DatabaseSettings =>
    isMySQL
      ? { databaseType: DatabaseType.MYSQL, mysqlVersion, ...chosenPassword, ...chosenCopies }
      : { databaseType: DatabaseType.POSTGRESQL, postgresVersion, documentDb: isDocumentDbEngine || documentDb, ...chosenPassword, ...chosenCopies, ...chosenServerless };


  useEffect(() => {
    listMyOrgs()
      .then((data) => {
        setOrgs(data);
        setOrgsLoaded(true);
        if (data.length === 1) setOrgId(data[0].id);
      })
      .catch((failure: unknown) => {
        setOrgsError(failure instanceof Error ? failure.message : String(failure));
      });
  }, []);

  const isPending = provision.isPending;
  const error = provision.error;
  const noOrgs = orgsLoaded && orgs.length === 0;
  // Where organizations cannot be created, a person with none waits for an invite.
  const { offered: canCreateOrg } = useOrgLifecycle();
  const fieldErrors = attempted
    ? validateFields({ projectName, orgId, postgresVersion: chosenVersion, needsVersion: !withoutDatabase, engineLabel: isMySQL ? 'MySQL' : 'PostgreSQL' })
    : {};

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setAttempted(true);
    const missing = validateFields({ projectName, orgId, postgresVersion: chosenVersion, needsVersion: !withoutDatabase, engineLabel: isMySQL ? 'MySQL' : 'PostgreSQL' });
    if (Object.keys(missing).length > 0 || passwordProblem(typedPassword)) return;
    const name = projectName.trim();
    let result: { projectId: string; password?: string };
    try {
      result = await provision.mutateAsync(
      withoutDatabase
        ? { projectName: name, orgId, noDatabase: true }
        : { projectName: name, orgId, ...databaseSettings() },
      );
    } catch {
      return; // shown below the form from provision.error
    }
    provision.reset();
    setPassword('');
    if (result.password) {
      setIssued({ projectId: result.projectId, password: result.password });
      return;
    }
    navigate(`/project/${result.projectId}`);
  };

  if (issued) {
    return (
      <div className="max-w-3xl mx-auto space-y-4" data-testid="provision-page">
        <ProjectPasswordPanel
          projectId={issued.projectId}
          password={issued.password}
          onDone={() => {
            const { projectId } = issued;
            setIssued(null);
            navigate(`/project/${projectId}`);
          }}
        />
      </div>
    );
  }

  return (
    <div className="max-w-3xl mx-auto space-y-8" data-testid="provision-page">
      <form onSubmit={handleSubmit} noValidate className="space-y-8">
        {/* Deployment Mode */}
        <div className="bg-surface-card border border-border-primary rounded-xl p-6 space-y-4">
          <h2 className="font-semibold text-text-primary">Deployment Mode</h2>
          <div className="grid grid-cols-2 gap-3" data-testid="deploy-mode-selector">
            {DEPLOY_MODES.map(({ mode, icon: Icon, label, desc, disabled }) => {
              const modeClass = optionTileClass(disabled, deployMode === mode);
              return (
              <button
                key={mode}
                type="button"
                onClick={() => !disabled && setDeployMode(mode)}
                disabled={disabled}
                data-testid={`deploy-mode-${mode}`}
                className={`p-4 rounded-xl border-2 text-left transition-all ${modeClass}`}
              >
                <Icon className="w-8 h-8 mb-2 text-text-primary" />
                <p className="font-semibold text-text-primary text-sm">{label}</p>
                <p className="text-xs text-text-tertiary mt-0.5">{desc}</p>
              </button>
              );
            })}
          </div>
        </div>

        {/* Instance Details */}
        <div className="bg-surface-card border border-border-primary rounded-xl p-6 space-y-5">
          <h2 className="font-semibold text-text-primary">Instance Details</h2>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div>
              <label htmlFor="provision-project-name" className="block text-sm font-medium text-text-primary mb-1.5">Project Name</label>
              <input
                id="provision-project-name"
                type="text" value={projectName} onChange={(e) => setProjectName(e.target.value)}
                placeholder="my-database" required
                aria-invalid={fieldErrors.projectName ? true : undefined}
                aria-describedby="provision-project-name-help"
                className="w-full px-4 py-2.5 bg-bg-tertiary border border-border-primary rounded-lg text-text-primary placeholder:text-text-tertiary focus:outline-none focus:ring-2 focus:ring-accent-primary"
              />
              {fieldErrors.projectName ? (
                <p id="provision-project-name-help" data-testid="project-name-error" className={fieldErrorClass}>{fieldErrors.projectName}</p>
              ) : (
                <p id="provision-project-name-help" className="text-xs text-text-tertiary mt-1">Up to {PROJECT_NAME_MAX} characters.</p>
              )}
            </div>
            <div>
              {noOrgs ? (
                <div data-testid="provision-no-orgs">
                  <p className="block text-sm font-medium text-text-primary mb-1.5">Organization</p>
                  <p className="text-sm text-text-secondary">
                    Every project belongs to an organization, and you are not in one yet.{' '}
                    <NoOrgNextStep canCreate={canCreateOrg} />
                  </p>
                </div>
              ) : (
                <>
                  <label htmlFor="provision-org-select" className="block text-sm font-medium text-text-primary mb-1.5">Organization</label>
                  <select
                    id="provision-org-select"
                    value={orgId} onChange={(e) => setOrgId(e.target.value)} required
                    aria-invalid={fieldErrors.orgId ? true : undefined}
                    className="w-full px-4 py-2.5 bg-bg-tertiary border border-border-primary rounded-lg text-text-primary focus:outline-none focus:ring-2 focus:ring-accent-primary"
                  >
                    <option value="">Select organization...</option>
                    {orgs.map((org) => (
                      <option key={org.id} value={org.id}>{org.name} ({org.tier})</option>
                    ))}
                  </select>
                </>
              )}
              {fieldErrors.orgId && (
                <p data-testid="org-error" className={fieldErrorClass}>
                  {noOrgs ? <NoOrgRequired canCreate={canCreateOrg} /> : fieldErrors.orgId}
                </p>
              )}
              {orgsError && (
                <p data-testid="orgs-error" className="text-xs text-color-error mt-1">
                  Organizations could not be loaded: {orgsError}
                </p>
              )}
            </div>
          </div>
        </div>

        {/* K8s-specific: DB Engine + Tier */}
        {deployMode === 'k8s' && (
          <>
            <div className="bg-surface-card border border-border-primary rounded-xl p-6 space-y-4">
              <h2 className="font-semibold text-text-primary">Database Engine</h2>
              <div className="grid grid-cols-2 md:grid-cols-4 gap-3">
                {engines.map(({ engine: option, icon, label, desc, disabled }) => (
                  <button key={option} type="button" onClick={() => !disabled && chooseEngine(option)} disabled={disabled}
                    data-testid={`engine-${option}`} aria-pressed={engine === option}
                    className={`p-4 rounded-xl border-2 text-left transition-all ${optionTileClass(disabled, engine === option)}`}
                  >
                    <div className="text-3xl mb-2">{icon}</div>
                    <p className="font-semibold text-text-primary text-sm">{label}</p>
                    <p className="text-xs text-text-tertiary mt-0.5">{desc}</p>
                  </button>
                ))}
              </div>
            </div>

            {withoutDatabase && (
              <p data-testid="no-database-note" className="text-sm text-text-secondary">
                The project starts with no database: run containers, functions and storage in it, and add a database
                later from the project overview. It counts toward your organization&apos;s projects either way.
              </p>
            )}
            {isMySQL && (
              <MySQLVersionPicker
                catalog={mysqlCatalog.data}
                isLoading={mysqlCatalog.isLoading}
                error={mysqlCatalog.error}
                version={mysqlVersion}
                onVersionChange={setMysqlVersion}
              />
            )}
            {!withoutDatabase && !isMySQL && (
              <PostgresVersionPicker
                catalog={catalog.data}
                isLoading={catalog.isLoading}
                error={catalog.error}
                version={postgresVersion}
                onVersionChange={chooseVersion}
                documentDb={documentDb}
                onDocumentDbChange={setDocumentDb}
                documentDbOnly={isDocumentDbEngine}
              />
            )}
            {fieldErrors.postgresVersion && (
              <p data-testid="version-error" className="text-sm text-color-error">{fieldErrors.postgresVersion}</p>
            )}
            {!withoutDatabase && (
              <div className="bg-surface-card border border-border-primary rounded-xl p-6">
                <DatabasePasswordField id="provision-database-password" label="Database password (optional)" value={password} onChange={setPassword} error={passwordError} />
              </div>
            )}

            <div className="bg-surface-card border border-border-primary rounded-xl p-6 space-y-4">
              <h2 className="font-semibold text-text-primary">Plan</h2>
              {selectedOrg ? (
                <div data-testid="provision-org-plan" className="p-4 rounded-xl border-2 border-border-primary bg-bg-tertiary">
                  <p className="font-semibold text-text-primary mb-2">{tierLabel(selectedOrg.tier)}</p>
                  {planConfig && (
                    <ul className="space-y-1">
                      {tierFeatures(planConfig, isMySQL).map((f) => (<li key={f} className="text-xs text-text-secondary">{'\u00b7'} {f}</li>))}
                    </ul>
                  )}
                  <p className="text-xs text-text-tertiary mt-2">Projects take their organization&apos;s plan.</p>
                  {copiesOn && singleHost && (
                    <p className="mt-3 text-xs text-text-tertiary" data-testid="provision-copies-single-host">
                      This installation runs one copy of each database. More copies need several machines.
                    </p>
                  )}
                  {copiesOffered > 1 && (
                    <CopiesChoice engine={engine} max={copiesOffered} value={copies} onChange={setCopies} />
                  )}
                  {serverlessOffered && <ServerlessChoice value={serverless} onChange={setServerlessChoice} />}
                </div>
              ) : (
                <p className="text-sm text-text-tertiary">Select an organization to see its plan.</p>
              )}
            </div>
          </>
        )}

        <PlanBudgetLeft orgId={orgId} />
        {error && (
          <div className="bg-red-900/20 border border-color-error rounded-lg p-4">
            <p data-testid="provision-error" className="text-color-error text-sm">{serverErrorMessage(error, 'The project was not created')}</p>
          </div>
        )}
        <div className="flex gap-3">
          <Button type="button" variant="secondary" className="flex-1" onClick={() => navigate('/instances')}>
            Cancel
          </Button>
          <Button
            type="submit"
            className="flex-1"
            data-testid="provision-submit"
            disabled={isPending}
          >
            {isPending && <><Loader2 className="w-4 h-4 mr-2 animate-spin inline" /> Provisioning...</>}
            {!isPending && withoutDatabase && <><Box className="w-4 h-4 mr-2 inline" /> Create project</>}
            {!isPending && !withoutDatabase && <><Database className="w-4 h-4 mr-2 inline" /> Provision Database</>}
          </Button>
        </div>
      </form>
    </div>
  );
}

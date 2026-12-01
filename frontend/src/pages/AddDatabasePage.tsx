import { useState } from 'react';
import { plainProvisionFailure } from '../utils/provisionFailure';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { Database, Loader2 } from 'lucide-react';
import { useAddDatabase, useInstance } from '../hooks/useProvisioning';
import { usePostgresCatalog, findMajor } from '../api/postgresCatalog';
import { PostgresVersionPicker } from '../components/PostgresVersionPicker';
import { MySQLVersionPicker } from '../components/MySQLVersionPicker';
import { useMySQLCatalog } from '../api/mysqlCatalog';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import type { DatabaseSettings } from '../types';
import { apiErrorMessage } from '../api/apps';
import { DOCUMENTDB_LABEL } from '../utils/engine';
import { Button } from '../components/Button';
import { secondaryButton } from '../components/containers/ContainerBits';
import { passwordProblem } from '../utils/databasePassword';
import { DatabasePasswordField } from '../components/DatabasePasswordField';
import { ProjectPasswordPanel } from '../components/ProjectPasswordPanel';

type Engine = 'POSTGRESQL' | 'DOCUMENTDB' | 'MYSQL';

const ENGINES: readonly { engine: Engine; icon: string; label: string; desc: string }[] = [
  { engine: 'POSTGRESQL', icon: '🐘', label: 'PostgreSQL', desc: 'Managed Postgres' },
  { engine: 'DOCUMENTDB', icon: '🍃', label: DOCUMENTDB_LABEL, desc: 'MongoDB wire protocol on PostgreSQL' },
  { engine: 'MYSQL', icon: '🐬', label: 'MySQL', desc: 'MySQL 8.4, TLS required' },
];

function tileClass(selected: boolean): string {
  return selected
    ? 'border-accent-primary bg-accent-primary/10'
    : 'border-border-primary bg-bg-tertiary hover:border-border-secondary';
}

export const ADD_DATABASE_NOTE =
  "It runs beside this project's containers, private by default, sized and backed up by your organization's plan.";

// Adds the database to a project created without one (EXC-426). The same
// choices as creating a project with a database; the project's plan sizes it
// and decides its backups, exactly as at creation.
// headless: Studio v2 puts its own page heading above the form.
export function AddDatabasePage({ headless = false }: { readonly headless?: boolean } = {}) {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const navigate = useNavigate();
  const { data: project } = useInstance(projectId);
  const catalog = usePostgresCatalog();
  const addDatabase = useAddDatabase(projectId);
  // MySQL ships dark behind its feature (ADR 0041), as on the create page.
  const { enabled: mysqlOn } = useFeatureEnabled('mysql');
  const mysqlCatalog = useMySQLCatalog(mysqlOn);
  const [mysqlVersion, setMysqlVersion] = useState('');

  const [engine, setEngine] = useState<Engine>('POSTGRESQL');
  const [postgresVersion, setPostgresVersion] = useState('');
  const [documentDb, setDocumentDb] = useState(false);
  const [failure, setFailure] = useState('');
  const { enabled: choosePasswordOn } = useFeatureEnabled('onetimecredentials');
  const [password, setPassword] = useState('');
  const [attempted, setAttempted] = useState(false);
  // The one-time password, held here only until the customer has saved it.
  const [issuedPassword, setIssuedPassword] = useState<string | null>(null);
  const documentDbOnly = engine === 'DOCUMENTDB';

  const chooseEngine = (next: Engine) => {
    setEngine(next);
    setDocumentDb(false);
    if (next === 'MYSQL' && !mysqlVersion) setMysqlVersion(mysqlCatalog.data?.defaultVersion ?? '');
    if (next === 'DOCUMENTDB' && !findMajor(catalog.data, postgresVersion)?.documentDb) setPostgresVersion('');
  };
  const chooseVersion = (version: string) => {
    setPostgresVersion(version);
    if (!findMajor(catalog.data, version)?.documentDb) setDocumentDb(false);
  };

  if (!project) {
    return (
      <div className="flex justify-center py-16">
        <Loader2 className="w-6 h-6 animate-spin text-text-tertiary" />
      </div>
    );
  }
  if (!project.noDatabase) {
    return (
      <div data-testid="add-database-has-one" className="max-w-xl mx-auto py-16 space-y-4 text-center">
        <p className="text-sm text-text-secondary">This project already has a database.</p>
        <Link to={`/project/${projectId}`} className={secondaryButton}>
          Back to overview
        </Link>
      </div>
    );
  }
  if (!project.canAddDatabase) {
    return (
      <p data-testid="add-database-not-allowed" className="max-w-xl mx-auto py-16 text-sm text-text-secondary text-center">
        This project has no database. Only an org admin or owner can add one.
      </p>
    );
  }

  const isMySQL = engine === 'MYSQL';
  const chosenVersion = isMySQL ? mysqlVersion : postgresVersion;
  const typedPassword = choosePasswordOn ? password : '';
  const passwordError = attempted ? passwordProblem(typedPassword) ?? undefined : undefined;
  const chosenPassword = typedPassword ? { password: typedPassword } : {};
  const databaseSettings = (): DatabaseSettings =>
    isMySQL
      ? { databaseType: 'MYSQL', mysqlVersion, ...chosenPassword }
      : { databaseType: 'POSTGRESQL', postgresVersion, documentDb: documentDbOnly || documentDb, ...chosenPassword };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setFailure('');
    setAttempted(true);
    if (passwordProblem(typedPassword)) return;
    const result = await addDatabase.mutateAsync(databaseSettings());
    addDatabase.reset();
    setPassword('');
    if (result.noDatabase && result.status !== 'PROVISIONING') {
      setFailure(result.failureMessage ?? plainProvisionFailure(result.failureReason, result.failureKind));
      return;
    }
    if (result.password) {
      setIssuedPassword(result.password);
      return;
    }
    navigate(`/project/${projectId}`);
  };

  if (issuedPassword) {
    return (
      <div className="max-w-3xl mx-auto" data-testid="add-database-page">
        <ProjectPasswordPanel
          projectId={projectId}
          password={issuedPassword}
          onDone={() => {
            setIssuedPassword(null);
            navigate(`/project/${projectId}`);
          }}
        />
      </div>
    );
  }

  const errorText = failure || (addDatabase.error ? apiErrorMessage(addDatabase.error, 'Could not add the database') : '');

  return (
    <form onSubmit={(e) => void handleSubmit(e).catch(() => undefined)} className="max-w-3xl mx-auto space-y-6" data-testid="add-database-page">
      {!headless && (
        <div>
          <h2 className="text-xl font-bold text-text-primary">Add a database</h2>
          <p className="text-sm text-text-tertiary mt-0.5">{ADD_DATABASE_NOTE}</p>
        </div>
      )}
      <div className="grid grid-cols-2 gap-3">
        {ENGINES.filter(({ engine: option }) => option !== 'MYSQL' || mysqlOn).map(({ engine: option, icon, label, desc }) => (
          <button key={option} type="button" onClick={() => chooseEngine(option)} aria-pressed={engine === option}
            data-testid={`add-engine-${option}`}
            className={`p-4 rounded-xl border-2 text-left transition-all ${tileClass(engine === option)}`}
          >
            <div className="text-3xl mb-2">{icon}</div>
            <p className="font-semibold text-text-primary text-sm">{label}</p>
            <p className="text-xs text-text-tertiary mt-0.5">{desc}</p>
          </button>
        ))}
      </div>
      {isMySQL ? (
        <MySQLVersionPicker
          catalog={mysqlCatalog.data}
          isLoading={mysqlCatalog.isLoading}
          error={mysqlCatalog.error}
          version={mysqlVersion}
          onVersionChange={setMysqlVersion}
        />
      ) : (
        <PostgresVersionPicker
          catalog={catalog.data}
          isLoading={catalog.isLoading}
          error={catalog.error}
          version={postgresVersion}
          onVersionChange={chooseVersion}
          documentDb={documentDb}
          onDocumentDbChange={setDocumentDb}
          documentDbOnly={documentDbOnly}
        />
      )}
      {choosePasswordOn && (
        <DatabasePasswordField id="add-database-password" label="Database password (optional)" value={password} onChange={setPassword} error={passwordError} />
      )}
      {errorText && (
        <p role="alert" className="text-sm text-red-400 break-words">
          {errorText}
        </p>
      )}
      <div className="flex gap-3">
        <Link to={`/project/${projectId}`} className={secondaryButton}>
          Cancel
        </Link>
        <Button type="submit" data-testid="add-database-submit" disabled={addDatabase.isPending || !chosenVersion}>
          {addDatabase.isPending
            ? <><Loader2 className="w-4 h-4 mr-2 animate-spin inline" /> Creating the database...</>
            : <><Database className="w-4 h-4 mr-2 inline" /> Add database</>}
        </Button>
      </div>
    </form>
  );
}

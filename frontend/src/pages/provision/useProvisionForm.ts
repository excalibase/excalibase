import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useProvisionDatabase } from '../../hooks/useProvisioning';
import { DatabaseType, type DatabaseSettings } from '../../types';
import { listMyOrgs, type Org } from '../../api/orgs';
import { useTiers } from '../../api/tiers';
import { usePostgresCatalog, findMajor, type PostgresMajor } from '../../api/postgresCatalog';
import { useMySQLCatalog } from '../../api/mysqlCatalog';
import { useFeatureEnabled, useMySQLOffered, useServerlessOffered, useSingleHost } from '../../hooks/useDeploymentMode';
import { passwordProblem } from '../../utils/databasePassword';
import { validateFields, type Engine } from './provisionModel';

interface Options {
  // The organization to start on when the person belongs to it; otherwise the only org, or none.
  readonly preferredOrgId?: string;
  // Where the browser goes with the new project's id, once its one-time password (if any) is saved.
  readonly landing?: (projectId: string) => string;
}

// The state and the create request of the new-project form, shared by the first form and the console's.
export function useProvisionForm({ preferredOrgId, landing }: Options = {}) {
  const navigate = useNavigate();
  const provision = useProvisionDatabase();

  const [orgs, setOrgs] = useState<Org[]>([]);
  const [orgsLoaded, setOrgsLoaded] = useState(false);
  const [orgsError, setOrgsError] = useState('');
  // Errors show once the user has tried to create, and clear as fields are fixed.
  const [attempted, setAttempted] = useState(false);
  const [projectName, setProjectName] = useState('');
  const [orgId, setOrgId] = useState('');
  // Once the person picks an organization here, the top bar's choice no longer overrides it.
  const [orgChosen, setOrgChosen] = useState(false);
  const chooseOrg = (id: string) => { setOrgChosen(true); setOrgId(id); };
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

  // The top bar's organization may arrive after the list; it applies until the person chooses one here.
  useEffect(() => {
    if (orgChosen) return;
    const preferred = orgs.find((org) => org.id === preferredOrgId);
    if (preferred) setOrgId(preferred.id);
  }, [orgs, preferredOrgId, orgChosen]);

  const engineLabel = isMySQL ? 'MySQL' : 'PostgreSQL';
  const fieldErrors = attempted
    ? validateFields({ projectName, orgId, postgresVersion: chosenVersion, needsVersion: !withoutDatabase, engineLabel })
    : {};

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setAttempted(true);
    const missing = validateFields({ projectName, orgId, postgresVersion: chosenVersion, needsVersion: !withoutDatabase, engineLabel });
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
    navigate(landing ? landing(result.projectId) : `/project/${result.projectId}`);
  };

  const finishIssued = () => {
    if (!issued) return;
    const { projectId } = issued;
    setIssued(null);
    navigate(landing ? landing(projectId) : `/project/${projectId}`);
  };

  return {
    provision, orgs, orgsLoaded, orgsError, noOrgs: orgsLoaded && orgs.length === 0,
    projectName, setProjectName, orgId, setOrgId: chooseOrg, selectedOrg, planConfig,
    engine, chooseEngine, isMySQL, isDocumentDbEngine, withoutDatabase,
    postgresVersion, chooseVersion, documentDb, setDocumentDb, mysqlVersion, setMysqlVersion,
    mysqlOffered, mysqlCatalog, catalog, documentDbClosed,
    copiesOn, copies, setCopies, copiesOffered, singleHost,
    serverlessOffered, serverless, setServerlessChoice,
    password, setPassword, passwordError, fieldErrors,
    issued, finishIssued, handleSubmit,
  };
}

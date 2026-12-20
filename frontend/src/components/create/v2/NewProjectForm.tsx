import { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { useCurrentOrg } from '../../../hooks/useMemberOrgs';
import { useAppHostingEnabled, useOrgLifecycle, useSitesEnabled } from '../../../hooks/useDeploymentMode';
import { useProvisionForm } from '../../../pages/provision/useProvisionForm';
import { NoOrgRequired, NoOrgNextStep } from '../../../pages/provision/NoOrgNotes';
import { COPY_MEANING, PROJECT_NAME_MAX } from '../../../pages/provision/provisionModel';
import { serverErrorMessage } from '../../../utils/serverError';
import { PERMANENCE } from '../../PostgresVersionPicker';
import { useHoldSecret } from '../../../hooks/useHoldSecret';
import { DatabasePasswordField } from '../../DatabasePasswordField';
import { ProjectPasswordPanel } from '../../ProjectPasswordPanel';
import { ServerlessChoice } from '../../ServerlessChoice';
import { PlanSummary } from './PlanSummary';
import { StartWith, startCards } from './StartWith';
import { VersionSelect } from './VersionSelect';
import { engineOf, landingOf, type Start } from './startOptions';

const CARD = 'flex flex-col gap-2 rounded-xl border border-border-primary bg-surface-card p-4';
const HINT = 'text-xs text-text-tertiary';

// The New project page of the console layout: the name, what the project starts with, and the plan it will use.
// The create request, its checks and the one-time password are those of the first form (useProvisionForm).
export function NewProjectForm() {
  const navigate = useNavigate();
  const { org: current } = useCurrentOrg();
  const [start, setStart] = useState<Start>('postgres');
  const f = useProvisionForm({ preferredOrgId: current?.id, landing: landingOf(start) });
  const apps = useAppHostingEnabled().enabled;
  const sites = useSitesEnabled().enabled;
  const { offered: canCreateOrg } = useOrgLifecycle();
  // The password is shown once: while it is on screen, and while the request that makes it is out, leaving asks first.
  useHoldSecret('db-password', f.issued !== null || (f.provision.isPending && !f.withoutDatabase));
  const cards = startCards({ mysql: f.mysqlOffered, apps, sites, documentDbReason: f.documentDbClosed });

  const choose = (next: Start) => { setStart(next); f.chooseEngine(engineOf(next)); };
  if (f.issued) {
    return <div className="mx-auto max-w-3xl" data-testid="provision-page"><ProjectPasswordPanel projectId={f.issued.projectId} password={f.issued.password} onDone={f.finishIssued} /></div>;
  }

  const majors = (f.catalog.data?.majors ?? []).filter((m) => start !== 'documentdb' || m.documentDb)
    .map((m) => ({ value: m.major, label: m.available ? m.major : `${m.major} · Not published yet`, disabled: !m.available }));
  const versionChoice = (card: Start) => {
    if (card === 'mysql') {
      return <VersionSelect label="MySQL version" versions={(f.mysqlCatalog.data?.versions ?? []).map((v) => ({ value: v.version }))} value={f.mysqlVersion} onChange={f.setMysqlVersion}
        isLoading={f.mysqlCatalog.isLoading} error={f.mysqlCatalog.error} testId="mysql-version-error" />;
    }
    if (card !== 'postgres' && card !== 'documentdb') return null;
    return (
      <>
        <VersionSelect label={card === 'postgres' ? 'Postgres version' : 'Postgres version for DocumentDB'} text={card === 'postgres' ? 'Version' : 'Postgres version'} versions={majors} value={f.postgresVersion} onChange={f.chooseVersion}
          isLoading={f.catalog.isLoading} error={f.catalog.error} placeholder="Choose a version" testId="pg-version-error" />
        <span data-testid="documentdb-permanence" className="text-xs text-text-tertiary">{PERMANENCE}</span>
      </>
    );
  };
  const error = f.provision.error;
  return (
    <div className="flex flex-wrap items-start gap-7" data-testid="provision-page">
      <form onSubmit={f.handleSubmit} noValidate className="flex max-w-[860px] flex-[3_1_560px] flex-col gap-5">
        <div>
          <Link to="/instances" className="text-[13px] text-purple-300 hover:underline">‹ Projects</Link>
          <h1 className="mt-1.5 text-2xl font-semibold tracking-tight text-text-primary">New project</h1>
          <p className="mt-1.5 text-[13px] text-text-tertiary">A project holds everything for one product: a database, apps, sites and storage. Start with one thing now and add the rest later.</p>
        </div>

        <div className={CARD}>
          <label htmlFor="pname" className="text-sm font-semibold text-text-primary">Project name</label>
          <input id="pname" className="inp max-w-[420px]" placeholder="reading-list" value={f.projectName} onChange={(e) => f.setProjectName(e.target.value)}
            aria-invalid={f.fieldErrors.projectName ? true : undefined} aria-describedby="pname-help" />
          {f.fieldErrors.projectName
            ? <p id="pname-help" data-testid="project-name-error" className="text-xs text-red-400">{f.fieldErrors.projectName}</p>
            : <span id="pname-help" className={HINT}>Up to {PROJECT_NAME_MAX} characters. You can rename it later.</span>}
          {f.noOrgs && (
            <p data-testid="provision-no-orgs" className="text-sm text-text-secondary">
              Every project belongs to an organization, and you are not in one yet. <NoOrgNextStep canCreate={canCreateOrg} />
            </p>
          )}
          {f.fieldErrors.orgId && f.noOrgs && <p data-testid="org-error" className="text-xs text-red-400"><NoOrgRequired canCreate={canCreateOrg} /></p>}
          {f.orgsError && <p data-testid="orgs-error" className="text-xs text-red-400">Organizations could not be loaded: {f.orgsError}</p>}
        </div>

        <StartWith cards={cards} value={start} onChange={choose} extra={versionChoice} />
        {f.fieldErrors.postgresVersion && <p data-testid="version-error" className="text-sm text-red-400">{f.fieldErrors.postgresVersion}</p>}
        {start === 'empty' && <p data-testid="no-database-note" className={HINT}>The project starts with no database. It counts toward your organization&apos;s projects either way.</p>}
        {(start === 'image' || start === 'site') && <p className={HINT}>The project is created empty, then {start === 'image' ? 'the Add app dialog opens' : 'the New site form opens'}.</p>}

        {!f.withoutDatabase && (
          <div className={CARD}>
            <DatabasePasswordField id="provision-database-password" label="Database password (optional)" value={f.password} onChange={f.setPassword} error={f.passwordError} />
          </div>
        )}

        {f.selectedOrg && (f.copiesOffered > 1 || f.serverlessOffered || (f.singleHost && !f.withoutDatabase)) && (
          <div className={CARD}>
            {f.singleHost && <p className={HINT} data-testid="provision-copies-single-host">This installation runs one copy of each database. More copies need several machines.</p>}
            {f.copiesOffered > 1 && <CopiesSelect max={f.copiesOffered} mysql={f.isMySQL} value={f.copies} onChange={f.setCopies} />}
            {f.serverlessOffered && <ServerlessChoice value={f.serverless} onChange={f.setServerlessChoice} />}
          </div>
        )}

        {error && <p role="alert" data-testid="provision-error" className="rounded-lg border border-red-500/30 bg-red-500/10 px-4 py-3 text-sm text-red-400">{serverErrorMessage(error, 'The project was not created')}</p>}
        <div className="flex flex-wrap items-center gap-2">
          <button type="submit" className="pri" data-testid="provision-submit" disabled={f.provision.isPending}>
            {f.provision.isPending && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />}
            {f.provision.isPending ? 'Creating...' : 'Create project'}
          </button>
          <button type="button" className="btn" onClick={() => navigate('/instances')}>Cancel</button>
          {!f.withoutDatabase && <span className={HINT}>A database password is shown once after creation. We never show it again.</span>}
        </div>
      </form>
      <PlanSummary orgs={f.orgs} org={f.selectedOrg} onOrgChange={f.setOrgId} plan={f.planConfig} mysql={f.isMySQL}
        orgError={f.fieldErrors.orgId && !f.noOrgs ? f.fieldErrors.orgId : undefined} />
    </div>
  );
}

function CopiesSelect({ max, mysql, value, onChange }: { readonly max: number; readonly mysql: boolean; readonly value: number; readonly onChange: (copies: number) => void }) {
  const options = Array.from({ length: max }, (_, index) => index + 1).filter((count) => !mysql || count % 2 === 1);
  return (
    <label className="flex flex-wrap items-center gap-2 text-xs text-text-secondary">
      Copies
      <select data-testid="provision-copies" value={value} onChange={(event) => onChange(Number(event.target.value))} className="inp px-2 py-1">
        {options.map((count) => <option key={count} value={count}>{count}</option>)}
      </select>
      <span className="text-text-tertiary">{COPY_MEANING[value]}. Each copy runs on its own machine and counts against the plan.</span>
    </label>
  );
}

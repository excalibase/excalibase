import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button } from '../components/Button';
import { Box, Database, Loader2, Server, Cloud } from 'lucide-react';
import { PostgresVersionPicker } from '../components/PostgresVersionPicker';
import { MySQLVersionPicker } from '../components/MySQLVersionPicker';
import { useOrgLifecycle } from '../hooks/useDeploymentMode';
import { serverErrorMessage } from '../utils/serverError';
import { PlanBudgetLeft } from '../components/PlanBudgetLeft';
import { DatabasePasswordField } from '../components/DatabasePasswordField';
import { ProjectPasswordPanel } from '../components/ProjectPasswordPanel';
import { ServerlessChoice } from '../components/ServerlessChoice';
import { NoOrgNextStep, NoOrgRequired } from './provision/NoOrgNotes';
import { useProvisionForm } from './provision/useProvisionForm';
import { COPY_MEANING, ENGINES, PROJECT_NAME_MAX, tierFeatures, tierLabel, type Engine } from './provision/provisionModel';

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

const fieldErrorClass = 'text-xs text-color-error mt-1';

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

export function ProvisionPage() {
  const navigate = useNavigate();
  const [deployMode, setDeployMode] = useState<DeployMode>('k8s');
  const f = useProvisionForm();
  const { provision, orgs, orgsError, noOrgs, projectName, setProjectName, orgId, setOrgId, selectedOrg, planConfig, engine, chooseEngine,
    isMySQL, withoutDatabase, mysqlVersion, setMysqlVersion, mysqlCatalog, catalog, documentDb, setDocumentDb, postgresVersion, chooseVersion,
    isDocumentDbEngine, copiesOn, copies, setCopies, copiesOffered, singleHost, serverlessOffered, serverless, setServerlessChoice,
    password, setPassword, passwordError, fieldErrors, issued, handleSubmit } = f;
  // Where organizations cannot be created, a person with none waits for an invite.
  const { offered: canCreateOrg } = useOrgLifecycle();
  const isPending = provision.isPending;
  const error = provision.error;
  const mysqlOffered = f.mysqlOffered;
  const engines = ENGINES.filter(({ engine: option }) => option !== 'MYSQL' || mysqlOffered).map((card) => {
    if (card.engine === 'DOCUMENTDB' && f.documentDbClosed) return { ...card, desc: f.documentDbClosed, disabled: true };
    return card;
  });

  if (issued) {
    return (
      <div className="max-w-3xl mx-auto space-y-4" data-testid="provision-page">
        <ProjectPasswordPanel
          projectId={issued.projectId}
          password={issued.password}
          onDone={f.finishIssued}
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

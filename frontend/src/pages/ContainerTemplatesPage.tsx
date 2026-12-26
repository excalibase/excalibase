import { useState } from 'react';
import { APPS_STAGE } from '../utils/stage';
import { Link, useParams } from 'react-router-dom';
import {
  formatBytes,
  templateRefusal,
  useAppTemplates,
  useDeployTemplate,
  useFirstDeploy,
  type AppTemplate,
  type FirstDeploy,
  type TemplateApp,
  type TemplateCategory,
  type TemplateCredential,
  type TemplateDeployResult,
  type TemplateVar,
} from '../api/appTemplates';
import { apiErrorMessage } from '../api/apps';
import { ReadFailed } from '../components/containers/ReadFailed';
import { isTrustRequired } from '../api/trust';
import { VerifyAccountCard } from '../components/trust/VerifyAccountCard';
import {
  ContainersHeader,
  HostingGate,
  Spinner,
  ToneBadge,
  primaryButton,
  secondaryButton,
} from '../components/containers/ContainerBits';
import type { Tone } from '../components/containers/appCopy';
import { TemplateInputs, inputsFilled } from '../components/containers/TemplateInputs';
import { useHoldSecret } from '../hooks/useHoldSecret';
import { formatAppSize } from '../components/services/v2/add/appSize';
import { RoleGate, RoleReason } from '../components/shared/RoleGate';
import { DISK_NOT_BACKED_UP } from '../utils/diskNotice';

const SOURCE_TEXT: Record<TemplateVar['source'], string> = {
  literal: '',
  generated: 'generated on deploy, kept as a secret',
  database: "from this project's database",
  app: 'from an app in this template',
  input: 'typed in by you on deploy, kept as a secret',
};

// Step-by-step guides for templates that need set-up outside Excalibase.
const TEMPLATE_GUIDES: Record<string, string> = {
  'cloudflare-tunnel': 'https://github.com/excalibase/excalibase/blob/main/docs/cloudflare-tunnel.md',
};

const CATEGORY_TEXT: Record<TemplateCategory, string> = {
  starter: 'Starter',
  database: 'Database',
  cache: 'Cache',
  queue: 'Queue',
  search: 'Search',
  monitoring: 'Monitoring',
  analytics: 'Analytics',
  network: 'Network',
};

function costLine(t: AppTemplate): string {
  const { fit } = t;
  const parts = [
    `Adds ${fit.appsNeeded} ${fit.appsNeeded === 1 ? 'app' : 'apps'} (${fit.appsHeld + fit.appsNeeded} of ${fit.appsAllowed} apps your ${fit.plan} plan allows)`,
    `each copy runs with ${formatAppSize(fit.appCpu, fit.appMemory)}`,
  ];
  if (fit.diskBytes > 0)
    parts.push(`disks ${formatBytes(fit.diskBytes)} in total (your plan allows up to ${formatBytes(fit.diskCapBytes)} per app)`);
  return parts.join(' · ');
}

function networkLine(t: AppTemplate): string | null {
  if (!t.needsPrivateNetwork) return null;
  if (t.fit.privateNetworkOn) return "Uses the project's private network, which is already on.";
  if (t.fit.canTurnOnPrivateNetwork)
    return "Turns on the project's private network: every app in this project can then reach every other app in it.";
  return "Turns on the project's private network, which only an org admin or owner can do.";
}

// A template can go in when the plan has room and, if it opens the network, the caller may open it.
function blocked(t: AppTemplate): boolean {
  if (t.fit.refusals.length > 0) return true;
  return t.needsPrivateNetwork && !t.fit.privateNetworkOn && !t.fit.canTurnOnPrivateNetwork;
}

function AppDetails({ app }: { readonly app: TemplateApp }) {
  const kind = app.internal
    ? `Internal service on port${(app.internalPorts ?? []).length > 1 ? 's' : ''} ${(app.internalPorts ?? []).join(', ')}`
    : `Public web app on port ${app.port}`;
  return (
    <li className="py-2">
      <p className="text-sm text-text-primary">
        <span className="font-medium">{app.name}</span> · {kind}
        {app.disk && ` · ${app.disk.size} disk at ${app.disk.mountPath}`}
        {app.minMemory && ` · needs at least ${app.minMemory} memory per copy`}
      </p>
      <p className="text-xs font-mono text-text-tertiary break-all">{app.image}</p>
      {app.args && app.args.length > 0 && (
        <p className="text-xs font-mono text-text-tertiary">args: {app.args.join(' ')}</p>
      )}
      {app.env.length > 0 && (
        <ul className="mt-1 space-y-0.5">
          {app.env.map((v) => (
            <li key={v.name} className="text-xs text-text-secondary">
              <code className="font-mono">{v.name}</code>{' '}
              {v.source === 'literal' ? <code className="font-mono">= {v.value}</code> : `— ${SOURCE_TEXT[v.source]}`}
              {v.showOnce && ', shown to you once after the deploy'}
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

function Credentials({ values, onSaved }: { readonly values: TemplateCredential[]; readonly onSaved: () => void }) {
  return (
    <div className="mt-2 rounded-lg border border-warn-border bg-warn-surface p-3" data-testid="template-credentials">
      <p className="text-xs text-text-primary">
        Copy these now and keep them somewhere safe: Excalibase stored them as secrets of the app and cannot show them again.
      </p>
      <ul className="mt-1 space-y-1">
        {values.map((v) => (
          <li key={`${v.app}.${v.name}`} className="text-xs">
            <code className="font-mono text-text-secondary">{v.name}</code>{' '}
            <code className="font-mono break-all select-all text-text-primary">{v.value}</code>
          </li>
        ))}
      </ul>
      <button type="button" className="btn mt-2" onClick={onSaved}>I have saved these</button>
    </div>
  );
}

const FIRST_DEPLOY_BADGE: Record<FirstDeploy['state'], { label: string; tone: Tone }> = {
  starting: { label: 'Preparing', tone: 'progress' },
  rolling: { label: 'Rolling out', tone: 'progress' },
  running: { label: 'Running', tone: 'success' },
  failed: { label: 'Failed', tone: 'error' },
  stalled: { label: 'Not running', tone: 'warning' },
};

function FirstDeployLine({ projectId, app, acceptedAt }: {
  readonly projectId: string;
  readonly app: TemplateDeployResult['apps'][number];
  readonly acceptedAt: string;
}) {
  const { data, error } = useFirstDeploy(projectId, app.id, acceptedAt);
  const progress: FirstDeploy = data ?? { state: 'starting' };
  const badge = FIRST_DEPLOY_BADGE[progress.state];
  return (
    <li className="flex flex-wrap items-center gap-2 text-xs" data-testid={`template-progress-${app.name}`}>
      <span className="font-medium text-text-primary">{app.name}</span>
      <ToneBadge label={badge.label} tone={badge.tone} />
      {progress.state === 'failed' && <span className="text-bad-text">Failed: {progress.reason}</span>}
      {progress.state === 'stalled' && (
        <span className="text-text-secondary">
          Still not running.{' '}
          <Link to={`/project/${projectId}/containers/${app.id}`} className="text-accent-primary-hover hover:underline">
            Open the app
          </Link>{' '}
          to see its deploys.
        </span>
      )}
      {error && <span className="text-text-tertiary">{apiErrorMessage(error, 'Could not read its status')}</span>}
    </li>
  );
}

function Deployed({ projectId, result, credentialsShown, onSaved }: {
  readonly projectId: string;
  readonly result: TemplateDeployResult;
  readonly credentialsShown: boolean;
  readonly onSaved: () => void;
}) {
  return (
    <div className="mt-3 rounded-lg border border-ok-border bg-ok-surface p-3 text-sm" data-testid="template-deployed">
      <p className="text-text-primary">
        Created {result.apps.map((a) => a.name).join(', ')}.
        {result.privateNetworkTurnedOn && " The project's private network is now on."}
      </p>
      <ul className="mt-2 space-y-1" data-testid="template-progress">
        {result.apps.map((app) => (
          <FirstDeployLine key={app.id} projectId={projectId} app={app} acceptedAt={result.acceptedAt} />
        ))}
      </ul>
      {credentialsShown && result.credentials && <Credentials values={result.credentials} onSaved={onSaved} />}
      <Link to={`/project/${projectId}/containers`} className="text-xs text-accent-primary-hover hover:underline">
        Go to Containers
      </Link>
    </div>
  );
}

function TemplateCard({ projectId, template }: { readonly projectId: string; readonly template: AppTemplate }) {
  const [open, setOpen] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [values, setValues] = useState<Record<string, string>>({});
  const deploy = useDeployTemplate(projectId);
  const [credentialsSaved, setCredentialsSaved] = useState(false);
  const network = networkLine(template);
  const turnsOnNetwork = template.needsPrivateNetwork && !template.fit.privateNetworkOn;
  const inputs = template.inputs ?? [];
  const guide = TEMPLATE_GUIDES[template.id];
  const showsOnce = template.apps.some((app) => app.env.some((v) => v.showOnce));
  const credentialsShown = (deploy.data?.credentials?.length ?? 0) > 0 && !credentialsSaved;
  // The generated values come back once: held from the click, while the request is out and while they are on screen.
  useHoldSecret('template-credentials', credentialsShown || (deploy.isPending && showsOnce));

  const close = () => {
    setConfirming(false);
    setValues({});
  };
  const confirm = () => {
    const typed = inputs.length > 0 ? values : undefined;
    close();
    deploy.mutate({ templateId: template.id, confirmPrivateNetwork: turnsOnNetwork, inputs: typed });
  };

  return (
    <div className="rounded-lg border border-border-primary bg-bg-secondary p-4" data-testid={`template-${template.id}`}>
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <h2 className="text-sm font-semibold text-text-primary">{template.name}</h2>
          <p className="text-sm text-text-secondary">{template.summary}</p>
        </div>
        <div className="flex gap-2 flex-shrink-0">
          {template.catalog && template.category && (
            <span data-testid="template-category">
              <ToneBadge label={CATEGORY_TEXT[template.category]} tone="neutral" />
            </span>
          )}
          <ToneBadge label={`${template.apps.length} ${template.apps.length === 1 ? 'app' : 'apps'}`} tone="neutral" />
        </div>
      </div>
      {template.catalog && (
        <p className="text-xs text-text-secondary mt-2" data-testid="template-self-managed">
          You run this service. Excalibase does not back it up, upgrade it or watch it.
        </p>
      )}
      {template.license && (
        <p className="text-xs text-text-tertiary mt-1" data-testid="template-license">
          Licence: {template.license}
        </p>
      )}
      {guide && (
        <a href={guide} target="_blank" rel="noreferrer" className="text-xs text-accent-primary-hover hover:underline" data-testid="template-guide">
          Set-up guide
        </a>
      )}
      <p className="text-xs text-text-secondary mt-2" data-testid="template-cost">{costLine(template)}</p>
      {network && (
        <p className="text-xs text-text-secondary mt-1 flex items-center gap-1" data-testid="template-network">
          {network}
        </p>
      )}
      {template.apps.some((app) => app.disk) && (
        <p className="text-xs text-text-secondary mt-1" data-testid="template-disk-notice">{DISK_NOT_BACKED_UP}</p>
      )}
      {template.needsDatabase && (
        <p className="text-xs text-text-secondary mt-1 flex items-center gap-1">
          {template.fit.databaseReady
            ? "Uses this project's database."
            : "Needs this project's database, which is not ready."}
        </p>
      )}
      {template.fit.refusals.length > 0 && (
        <ul role="alert" className="mt-2 list-disc pl-4 text-xs text-bad-text">
          {template.fit.refusals.map((reason) => (
            <li key={reason}>{reason}</li>
          ))}
        </ul>
      )}
      {open && (
        <div className="mt-3 border-t border-border-primary pt-2">
          {template.description && <p className="text-xs text-text-secondary mb-2">{template.description}</p>}
          <ul className="divide-y divide-border-primary" data-testid="template-apps">
            {template.apps.map((app) => (
              <AppDetails key={app.name} app={app} />
            ))}
          </ul>
        </div>
      )}
      {confirming && (
        <div className="mt-3 rounded-lg border border-warn-border bg-warn-surface p-3 text-xs text-text-primary">
          <p>
            This creates {template.apps.map((a) => a.name).join(' and ')} and deploys them.
            {turnsOnNetwork &&
              " It also turns on the project's private network: every app in this project will be able to connect to every other app in it."}{' '}
            If it cannot create them all, it removes what it created. A first deploy that fails stays on its app, to read and deploy again.
          </p>
          {inputs.length > 0 && (
            <TemplateInputs
              templateId={template.id}
              inputs={inputs}
              values={values}
              onChange={(name, value) => setValues((current) => ({ ...current, [name]: value }))}
            />
          )}
          <div className="mt-2 flex gap-2">
            <button
              type="button"
              className={primaryButton}
              onClick={confirm}
              disabled={!inputsFilled(inputs, values)}
              data-testid={`template-confirm-${template.id}`}
            >
              {turnsOnNetwork ? 'Turn on the network and deploy' : 'Deploy'}
            </button>
            <button type="button" className={secondaryButton} onClick={close}>
              Cancel
            </button>
          </div>
        </div>
      )}
      {deploy.isError && (
        <ul role="alert" className="mt-2 list-disc pl-4 text-xs text-bad-text">
          {templateRefusal(deploy.error).map((reason) => (
            <li key={reason}>{reason}</li>
          ))}
        </ul>
      )}
      {isTrustRequired(deploy.error) && <div className="mt-2"><VerifyAccountCard /></div>}
      {deploy.data && <Deployed projectId={projectId} result={deploy.data} credentialsShown={credentialsShown} onSaved={() => setCredentialsSaved(true)} />}
      <div className="mt-3 flex gap-2">
        <button
          type="button"
          className={secondaryButton}
          onClick={() => setOpen((v) => !v)}
          data-testid={`template-details-${template.id}`}
        >
          {open ? 'Hide details' : 'Details'}
        </button>
        <RoleGate projectId={projectId} need="developer" what="deploying a template" quiet>
          <button
            type="button"
            className={primaryButton}
            disabled={blocked(template) || deploy.isPending || confirming || !!deploy.data}
            onClick={() => setConfirming(true)}
            data-testid={`template-deploy-${template.id}`}
          >
            {deploy.isPending ? 'Deploying…' : 'Deploy'}
          </button>
        </RoleGate>
      </div>
    </div>
  );
}

function TemplateList({ projectId }: { readonly projectId: string }) {
  const { data: templates, error, refetch } = useAppTemplates(projectId);
  if (error) return <ReadFailed what="The templates" error={error} onRetry={() => { void refetch(); }} />;
  if (!templates) return <Spinner />;
  const starters = templates.filter((t) => !t.catalog);
  const catalog = templates.filter((t) => t.catalog);
  return (
    <div className="space-y-6" data-testid="templates-list">
      <div className="space-y-3" data-testid="templates-starters">
        {starters.map((t) => (
          <TemplateCard key={t.id} projectId={projectId} template={t} />
        ))}
      </div>
      {catalog.length > 0 && (
        <section className="space-y-3" data-testid="templates-catalog">
          <h2 className="text-sm font-semibold text-text-primary">Services you run</h2>
          {catalog.map((t) => (
            <TemplateCard key={t.id} projectId={projectId} template={t} />
          ))}
        </section>
      )}
    </div>
  );
}

export function ContainerTemplatesPage() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  return (
    <div data-testid="container-templates-page">
      <ContainersHeader
        title="Templates"
        mark={APPS_STAGE}
        subtitle="Deploy a set of apps, disks and variables in one step. The apps are created all or nothing; their first deploys follow. Only this project's apps count toward the plan's app limit: its database, its function runtime and previews are not apps."
        actions={
          <Link to={`/project/${projectId}/containers`} className={secondaryButton}>
            Containers
          </Link>
        }
      />
      <HostingGate>
        <RoleReason projectId={projectId} need="developer" what="deploying a template" />
        <TemplateList projectId={projectId} />
      </HostingGate>
    </div>
  );
}

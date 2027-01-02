import { useState } from 'react';
import { apiErrorMessage, useUpdateApp, type App } from '../../../../api/apps';
import { useCustomDomainsEnabled } from '../../../../hooks/useDeploymentMode';
import { useInstance } from '../../../../hooks/useProvisioning';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { Spinner } from '../../../containers/ContainerBits';
import { AppDiskCard } from '../../../containers/AppDiskCard';
import { AppDomains } from '../../../containers/AppDomains';
import { DeployPolicyCard } from '../../../containers/DeployPolicyCard';
import { describeTier } from '../../../containers/appCopy';
import { ExposureChoice } from '../../../containers/AppForm';
import { hasErrors, initialValues, toAppSubmission, validateAppForm, type AppFormErrors, type AppFormValues } from '../../../containers/appFormModel';
import { Field } from '../add/Field';
import { parseStartCommand, writeStartCommand } from '../add/startCommand';
import { Notice, Section } from '../sections';
import { DeleteAppCard } from './DeleteAppCard';
import { DiskSettings } from './DiskSettings';
import { AddressCard, RegistryNote, ResourcesCard } from './SettingsCards';

interface Props {
  readonly projectId: string;
  readonly app: App;
  readonly onDeleted: () => void;
}

const EDITABLE = ['image', 'port', 'internalPorts', 'replicas', 'healthCheckPath', 'diskMountPath', 'diskSize'] as const;

function SettingsForm({ projectId, app, canDevelop }: { readonly projectId: string; readonly app: App; readonly canDevelop: boolean }) {
  const { data: instance } = useInstance(projectId);
  const update = useUpdateApp(projectId, app.id);
  // The app these edits were started from. A newer one that arrives meanwhile never replaces the draft.
  const [base, setBase] = useState<App>(app);
  const [values, setValues] = useState<AppFormValues>(() => initialValues(app));
  const [command, setCommand] = useState(() => writeStartCommand(app.args ?? []));
  const [errors, setErrors] = useState<AppFormErrors & { command?: string }>({});
  const [saved, setSaved] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const changed = app.version !== base.version;
  const set = (patch: Partial<AppFormValues>) => { setSaved(false); setValues((v) => ({ ...v, ...patch })); };
  const maxReplicas = values.diskEnabled ? 1 : describeTier(app.tier).maxReplicas;
  const databaseName = instance?.databaseName || undefined;
  const reset = (from: App) => { setBase(from); setValues(initialValues(from)); setCommand(writeStartCommand(from.args ?? [])); setErrors({}); setFailure(null); setSaved(false); };

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (update.isPending) return;
    const found = validateAppForm(values, maxReplicas, databaseName);
    // Only the fields this form shows are held to the rules; a variable or a name set elsewhere is not its business.
    const mine = Object.fromEntries(EDITABLE.flatMap((key) => (found[key] ? [[key, found[key]]] : []))) as typeof errors;
    const start = parseStartCommand(command);
    if ('error' in start) mine.command = start.error;
    setErrors(mine);
    if (hasErrors(mine) || 'error' in start) return;
    setFailure(null);
    // The version the draft was made from: if the app moved on, the server refuses it instead of losing the other change.
    const submission = toAppSubmission(values, databaseName, base.internal === true);
    // Sent only when it was changed here.
    const input = command === writeStartCommand(base.args ?? []) ? submission.input : { ...submission.input, args: start.args };
    update.mutate({ ...submission, input, version: base.version }, {
      onSuccess: (written) => { setSaved(true); setBase((b) => ({ ...b, args: start.args, version: written.version ?? b.version })); },
      onError: (err) => setFailure(apiErrorMessage(err, 'The changes were not saved')),
    });
  };
  const disabled = !canDevelop;

  return (
    <form aria-label="App settings" onSubmit={submit} noValidate className="space-y-4">
      {changed && (
        <div role="alert" className="flex flex-wrap items-center gap-3 rounded-lg border border-warn-border bg-warn-surface px-4 py-3 text-sm text-warn-text">
          <span>The app changed since you opened these settings (a deploy or another person). Your edits are kept. Saving now is refused if it would overwrite that change; reload to start from the new settings.</span>
          <button type="button" className="btn" onClick={() => reset(app)}>Reload the app</button>
        </div>
      )}
      <Section id="app-source" title="Source">
        <ExposureChoice internal={values.internal} disabled={disabled} onChange={(internal) => set({ internal })} />
        <div className="grid gap-3 sm:grid-cols-2">
          <Field id="app-set-image" label="Image" error={errors.image}>
            <input id="app-set-image" className="inp font-mono" value={values.image} disabled={disabled} onChange={(e) => set({ image: e.target.value })} />
          </Field>
          {!values.internal && (
            <Field id="app-set-port" label="Port the app listens on" error={errors.port}>
              <input id="app-set-port" className="inp" inputMode="numeric" value={values.port} disabled={disabled} onChange={(e) => set({ port: e.target.value })} />
            </Field>
          )}
          <Field id="app-set-internal" label="Internal TCP ports" hint="Only this project's apps reach these, e.g. 6379." error={errors.internalPorts}>
            <input id="app-set-internal" className="inp" value={values.internalPorts} disabled={disabled} onChange={(e) => set({ internalPorts: e.target.value })} />
          </Field>
          <Field id="app-set-replicas" label="Copies" hint="0 keeps the app stopped." error={errors.replicas}>
            <select id="app-set-replicas" className="inp" value={values.replicas} disabled={disabled} onChange={(e) => set({ replicas: e.target.value })}>
              {Array.from({ length: maxReplicas + 1 }, (_, n) => <option key={n} value={String(n)}>{n}</option>)}
            </select>
          </Field>
          {!values.internal && (
            <Field id="app-set-health" label="Health check path" hint="A path that answers when the app is ready, e.g. /healthz. While it answers with an error, the app may get no visitors." error={errors.healthCheckPath}>
              <input id="app-set-health" className="inp font-mono" value={values.healthCheckPath} disabled={disabled} onChange={(e) => set({ healthCheckPath: e.target.value })} />
            </Field>
          )}
          <Field id="app-set-start" label="Start command" hint="Empty uses the image's own." error={errors.command}>
            <input id="app-set-start" className="inp font-mono" value={command} placeholder="Use the image default" disabled={disabled} onChange={(e) => { setSaved(false); setCommand(e.target.value); }} />
          </Field>
        </div>
        <DiskSettings values={values} errors={errors} disabled={disabled} onChange={set} />
        <RegistryNote projectId={projectId} image={values.image} />
        <p className="text-xs text-text-tertiary">Changes take effect on the next deploy.</p>
      </Section>
      {canDevelop && (
        <div className="flex flex-wrap items-center gap-2">
          <button type="submit" className="pri" disabled={update.isPending}>Save changes</button>
          <button type="button" className="btn" onClick={() => reset(base)}>Discard</button>
          {saved && <output className="text-xs text-ok-text">Saved. The new settings apply on the next deploy.</output>}
        </div>
      )}
      {failure && <p role="alert" className="break-words text-sm text-bad-text">{failure}</p>}
    </form>
  );
}

export function AppSettingsTab({ projectId, app, onDeleted }: Props) {
  const { canDevelop, isLoading: roleLoading } = useProjectRole(projectId);
  const customDomains = useCustomDomainsEnabled();
  if (roleLoading) return <Spinner />;
  return (
    <div className="space-y-4" data-testid="app-settings">
      {!canDevelop && <Notice testId="app-readonly">You are a Viewer on this project: you can read the settings. Changing them needs the Developer role.</Notice>}
      <SettingsForm projectId={projectId} app={app} canDevelop={canDevelop} />
      <AddressCard app={app} />
      {customDomains && <AppDomains projectId={projectId} appId={app.id} />}
      <ResourcesCard app={app} />
      <DeployPolicyCard app={app} canEdit={canDevelop} />
      {app.disk && <AppDiskCard app={{ ...app, disk: app.disk }} />}
      {canDevelop && <DeleteAppCard app={app} onDeleted={onDeleted} />}
    </div>
  );
}

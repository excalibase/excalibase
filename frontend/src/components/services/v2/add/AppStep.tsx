import { useEffect, useState, type FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { PartialSaveError, apiErrorMessage, deployApp, useCreateApp, type App } from '../../../../api/apps';
import { useDatabaseOptions } from '../../../../api/projectDatabases';
import { useRegistryCredentials, useSetRegistryCredential } from '../../../../api/registryCredentials';
import { isTrustRequired } from '../../../../api/trust';
import { ExposureChoice } from '../../../containers/AppForm';
import { hasErrors, initialValues, toAppSubmission, validateAppForm, type AppFormErrors, type EnvRow } from '../../../containers/appFormModel';
import { VerifyAccountCard } from '../../../trust/VerifyAccountCard';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { AppVariables } from './AppVariables';
import { Field } from './Field';
import { ADD_LOGIN, RegistryLoginField, type NewLogin } from './RegistryLoginField';
import { PUBLIC_IMAGE, imageRegistry, loginProblem } from './registryHost';
import { parseStartCommand } from './startCommand';
import { HINT } from './fieldStyles';
import { appSizeNote, usePlanFit } from './appSize';

interface Props {
  readonly projectId: string;
  readonly name: string;
  readonly databaseName?: string;
  readonly mysql?: boolean;
  readonly onBack: () => void;
  readonly onCancel: () => void;
  readonly onCreated: (app: App) => void;
  // The container exists but one secret was not stored: finish it on its edit page.
  readonly onPartial: (app: App, message: string) => void;
  // The app exists but its first deploy was refused.
  readonly onDeployFailed: (app: App, message: string) => void;
  // True while a request is out, so the dialog cannot be closed under it.
  readonly onBusy?: (busy: boolean) => void;
}

const LOGIN_MISSING = 'Enter the username and the password or token for this login.';
const NO_LOGIN: NewLogin = { registry: '', username: '', password: '' };

// Step 2 of adding an app from an image: what to run, how to reach it, and what it starts with.
export function AppStep({ projectId, name, databaseName: ownName, mysql, onBack, onCancel, onCreated, onPartial, onDeployFailed, onBusy }: Props) {
  const queryClient = useQueryClient();
  const databases = useDatabaseOptions(projectId, ownName ? { databaseName: ownName, databaseType: mysql ? 'MYSQL' : 'POSTGRESQL' } : undefined);
  const databaseName = databases[0]?.ref;
  const [values, setValues] = useState(() => initialValues());
  const [command, setCommand] = useState('');
  const [choice, setChoice] = useState(PUBLIC_IMAGE);
  const [login, setLogin] = useState(NO_LOGIN);
  const [draft, setDraft] = useState<EnvRow | null>(null);
  const [errors, setErrors] = useState<AppFormErrors & { command?: string; login?: string }>({});
  const [failure, setFailure] = useState<unknown>(null);
  const sizeNote = appSizeNote(usePlanFit(projectId));
  const saved = useRegistryCredentials(projectId).data ?? [];
  const saveLogin = useSetRegistryCredential(projectId);
  const create = useCreateApp(projectId);
  const [deploying, setDeploying] = useState(false);
  const busy = create.isPending || saveLogin.isPending || deploying;
  useEffect(() => {
    onBusy?.(busy);
    return () => onBusy?.(false);
  }, [busy, onBusy]);
  const set = (patch: Partial<typeof values>) => setValues((current) => ({ ...current, ...patch }));

  const chooseLogin = (next: string) => {
    setChoice(next);
    if (next === ADD_LOGIN && login.registry === '') setLogin({ ...login, registry: imageRegistry(values.image) });
  };

  // The button says "Deploy app", so the app it creates is deployed at once.
  const deploy = async (app: App) => {
    setDeploying(true);
    try {
      await deployApp(projectId, app.id);
    } catch (err) {
      onDeployFailed(app, `The app was created, but the deploy did not start: ${apiErrorMessage(err, 'try Deploy on the app')}`);
      return;
    } finally {
      setDeploying(false);
      // The new app's card may already have read an empty list, which it would keep showing.
      void queryClient.invalidateQueries({ queryKey: ['apps', projectId, app.id, 'deploys'] });
    }
    onCreated(app);
  };

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    setFailure(null);
    const all = { ...values, name, env: draft ? [...values.env, draft] : values.env };
    const start = parseStartCommand(command);
    const found: typeof errors = validateAppForm(all, 1, databaseName);
    if ('error' in start) found.command = start.error;
    const mismatch = choice === ADD_LOGIN ? undefined : loginProblem(choice, values.image);
    if (mismatch) found.login = mismatch;
    if (choice === ADD_LOGIN && (!login.username.trim() || !login.password.trim() || !login.registry.trim())) found.login = LOGIN_MISSING;
    setErrors(found);
    if (hasErrors(found) || 'error' in start) return;
    try {
      if (choice === ADD_LOGIN) await saveLogin.mutateAsync({ registry: login.registry.trim(), username: login.username.trim(), password: login.password.trim() });
      const { input, secrets } = toAppSubmission(all, databaseName);
      await deploy(await create.mutateAsync({ input: start.args.length > 0 ? { ...input, args: start.args } : input, secrets }));
    } catch (err) {
      if (err instanceof PartialSaveError) onPartial(err.app, err.message);
      else setFailure(err);
    }
  };

  return (
    <form onSubmit={(event) => void submit(event)} noValidate className="flex flex-col" data-testid="add-app-step">
      <div className="flex flex-col gap-4 px-5 py-4 text-[13px]">
        <div className="grid gap-3 sm:grid-cols-2">
          <Field id="app-image" label="Image" hint="Your CI builds and pushes it. We pull and run it." error={errors.image}>
            <input id="app-image" className="inp font-mono" value={values.image} placeholder="ghcr.io/you/api:1.4" onChange={(event) => set({ image: event.target.value })} />
          </Field>
          <RegistryLoginField saved={saved} choice={choice} login={login} error={errors.login} onChoice={chooseLogin} onLogin={setLogin} />
        </div>
        <ExposureChoice internal={values.internal} onChange={(internal) => set({ internal })} />
        <div className="grid gap-3 sm:grid-cols-3">
          {values.internal ? (
            <Field id="app-internal-ports" label="Internal TCP ports" hint="Only this project's apps reach these, e.g. 6379." error={errors.internalPorts}>
              <input id="app-internal-ports" className="inp" value={values.internalPorts} placeholder="6379" onChange={(event) => set({ internalPorts: event.target.value })} />
            </Field>
          ) : (
            <>
              <Field id="app-port" label="Port" hint="The port your app listens on." error={errors.port}>
                <input id="app-port" className="inp" inputMode="numeric" value={values.port} onChange={(event) => set({ port: event.target.value })} />
              </Field>
              <Field id="app-health" label="Health check path" error={errors.healthCheckPath}>
                <input id="app-health" className="inp font-mono" value={values.healthCheckPath} placeholder="/healthz" onChange={(event) => set({ healthCheckPath: event.target.value })} />
              </Field>
            </>
          )}
          <Field id="app-start" label="Start command" note="optional" error={errors.command}>
            <input id="app-start" className="inp font-mono" value={command} placeholder="Use the image default" onChange={(event) => setCommand(event.target.value)} />
          </Field>
        </div>
        <AppVariables rows={values.env} errors={errors.env} databases={databases} onRows={(env) => set({ env })} onDraft={setDraft} />
        <p className={HINT}>{sizeNote && `${sizeNote} `}{values.internal ? 'The app gets no address; the other apps of this project reach it on its internal ports, with the private network on.' : 'The app gets an address on the platform; add your own domain later in Settings.'}</p>
        {isTrustRequired(failure) && <VerifyAccountCard />}
        {failure != null && !isTrustRequired(failure) && <ErrorState title={apiErrorMessage(failure, 'The app could not be created')}>Nothing was deployed. Fix the problem and deploy again.</ErrorState>}
      </div>
      <div className="flex items-center gap-2 border-t border-border-primary px-5 py-3.5">
        <button type="button" className="btn ml-auto shrink-0 whitespace-nowrap" onClick={onBack} disabled={busy}>Back</button>
        <button type="button" className="btn shrink-0 whitespace-nowrap" onClick={onCancel} disabled={busy}>Cancel</button>
        <button type="submit" className="pri shrink-0 whitespace-nowrap disabled:opacity-60" disabled={busy}>{busy ? 'Deploying…' : 'Deploy app'}</button>
      </div>
    </form>
  );
}

import { useRef, useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { apiErrorMessage } from '../../../../api/apps';
import { useCreateBucket } from '../../../../hooks/useStorage';
import { useAddDatabase } from '../../../../hooks/useProvisioning';
import { isValidAppName } from '../../../containers/appName';
import { passwordProblem } from '../../../../utils/databasePassword';
import { plainAddFailure } from '../../../../utils/provisionFailure';
import { bucketNameProblem } from '../../../../pages/StoragePage';
import { ProjectPasswordPanel } from '../../../ProjectPasswordPanel';
import { PlanBudgetLeft } from '../../../PlanBudgetLeft';
import { appRoom, appSizeNote, databaseSizeNote, usePlanFit } from './appSize';
import { useTiers } from '../../../../api/tiers';
import { useServerlessOffered } from '../../../../hooks/useDeploymentMode';
import type { ServiceRef } from '../panelState';
import { continueRoute, dialogChoices, type AddKind } from './addModel';
import { ChoiceList } from './ChoiceList';
import { DatabaseFields } from './DatabaseFields';
import { databaseSettings } from './engineOptions';
import { Field } from './Field';
import { HINT } from './fieldStyles';
import type { ProjectServices } from '../useProjectServices';

const APP_NAME_PROBLEM = 'Use 2 to 50 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit. Names starting with proj- are reserved.';
const PLAN_TAIL = 'Databases and buckets are created in one step; apps continue to a second step, sites and functions on their own page.';

interface Props {
  readonly projectId: string;
  readonly services: ProjectServices;
  readonly kind: AddKind;
  readonly name: string;
  readonly onName: (name: string) => void;
  readonly onKind: (kind: AddKind) => void;
  readonly onCancel: () => void;
  readonly onApp: () => void;
  readonly onCreated: (ref: ServiceRef | null) => void;
  // True while a one-time secret is on screen, so the dialog cannot be dismissed.
  readonly onSecret: (showing: boolean) => void;
  // True while the request that answers with that secret is in flight.
  readonly onBusy: (busy: boolean) => void;
}

// Step 1: pick a service and give it what it needs. A database and a bucket are made here; an app goes on to step 2.
export function ChoiceStep({ projectId, services, kind, name, onName, onKind, onCancel, onApp, onCreated, onSecret, onBusy }: Props) {
  const navigate = useNavigate();
  const addDatabase = useAddDatabase(projectId);
  const createBucket = useCreateBucket(projectId);
  const [engine, setEngine] = useState('');
  const [password, setPassword] = useState('');
  const [isPublic, setIsPublic] = useState(false);
  const [problem, setProblem] = useState<string | undefined>();
  const [passwordError, setPasswordError] = useState<string | undefined>();
  const [failure, setFailure] = useState('');
  const [issued, setIssued] = useState<string | null>(null);
  const busy = useRef(false);
  const choices = dialogChoices(services, kind);
  const fit = usePlanFit(projectId);
  const tiers = useTiers();
  const serverlessOn = useServerlessOffered();
  const appNote = appSizeNote(fit) ?? '';
  const databaseNote = databaseSizeNote(fit?.plan, tiers.data, serverlessOn);
  const room = kind === 'app' ? appRoom(fit, services.apps.length) : undefined;
  const choice = choices.find((entry) => entry.kind === kind);
  const needsEngine = kind === 'database' && engine === '';

  if (issued) return <ProjectPasswordPanel projectId={projectId} password={issued} onDone={() => onCreated(null)} />;

  const makeDatabase = async () => {
    const settings = databaseSettings(engine, password);
    const found = passwordProblem(password) ?? undefined;
    setPasswordError(found);
    if (!settings || found) return;
    onBusy(true);
    const result = await addDatabase.mutateAsync(settings).finally(() => onBusy(false));
    addDatabase.reset();
    if (result.noDatabase && result.status !== 'PROVISIONING') {
      setFailure(result.failureMessage ?? plainAddFailure(result.failureReason, result.failureKind));
    } else if (result.password) {
      onSecret(true);
      setIssued(result.password);
    } else onCreated(null);
  };
  const makeBucket = async () => {
    const found = bucketNameProblem(name) ?? undefined;
    setProblem(found);
    if (!found) onCreated({ kind: 'storage', id: (await createBucket.mutateAsync({ name, public: isPublic })).name });
  };
  const next = async () => {
    const route = continueRoute(kind, projectId, services.containerId);
    if (route) return navigate(route);
    if (kind === 'app') {
      const found = isValidAppName(name) ? undefined : APP_NAME_PROBLEM;
      setProblem(found);
      return found ? undefined : onApp();
    }
    return kind === 'database' ? makeDatabase() : makeBucket();
  };
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy.current) return;
    busy.current = true;
    setFailure('');
    try {
      await next();
    } catch (err) {
      setFailure(apiErrorMessage(err, 'The service could not be created'));
    } finally {
      busy.current = false;
    }
  };

  const pending = addDatabase.isPending || createBucket.isPending;
  return (
    <form onSubmit={(event) => void submit(event)} noValidate>
      <ChoiceList choices={choices} kind={kind} onKind={(picked) => { setProblem(undefined); setFailure(''); onKind(picked); }} />
      {services.database && !services.canAdmin && (
        <p data-testid="add-another-database-admin-only" className={`${HINT} px-5 pb-3`}>Only an org admin or owner can add another database.</p>
      )}
      {kind === 'sibling' && <div className="px-5 pb-3"><PlanBudgetLeft orgId={services.project?.orgId} /></div>}
      {room && <p role={room.full ? 'alert' : undefined} data-testid="apps-used" className={`px-5 pb-3 text-[13px] ${room.full ? 'text-warn-text' : 'text-text-secondary'}`}>{room.note}</p>}
      {((kind === 'app' && !room?.full) || kind === 'storage') && (
        <div className="flex flex-wrap gap-3 px-5 pb-4">
          <Field id="add-name" className="flex-1 basis-56" label="Name" error={problem} hint={kind === 'storage' ? '3 to 63 lowercase letters, digits and hyphens.' : undefined}>
            <input id="add-name" className="inp" value={name} maxLength={63} placeholder={kind === 'app' ? 'api' : 'avatars'} aria-invalid={problem ? true : undefined} onChange={(event) => onName(event.target.value)} />
          </Field>
          {kind === 'storage' && (
            <label className="flex flex-1 basis-56 items-center gap-2 self-end pb-2 text-[13px] text-text-secondary">
              <input type="checkbox" checked={isPublic} onChange={(event) => setIsPublic(event.target.checked)} /> Public: anyone can read files without signing in
            </label>
          )}
        </div>
      )}
      {kind === 'database' && <DatabaseFields engine={engine} password={password} passwordError={passwordError} onEngine={setEngine} onPassword={setPassword} />}
      {failure && <p role="alert" className="px-5 pb-3 text-[13px] text-bad-text">{failure}</p>}
      <p className={`${HINT} px-5 pb-4`}>{kind === 'app' ? `${appNote} ${PLAN_TAIL}`.trim() : `${databaseNote} ${PLAN_TAIL}`}</p>
      <div className="flex items-center gap-2 border-t border-border-primary px-5 py-3.5">
        <button type="button" className="btn ml-auto shrink-0 whitespace-nowrap disabled:opacity-60" disabled={addDatabase.isPending} onClick={onCancel}>Cancel</button>
        <button type="submit" className="pri shrink-0 whitespace-nowrap disabled:opacity-60" disabled={pending || needsEngine || room?.full === true}>{pending ? 'Creating…' : (choice?.cta ?? 'Continue')}</button>
      </div>
    </form>
  );
}

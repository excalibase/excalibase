import { useEffect, useState, type ReactNode } from 'react';
import { Clock, RotateCcw } from 'lucide-react';
import {
  useRestoreFromBackup,
  useRestoreJob,
  RESTORE_LIMIT_CODE,
  RESTORE_RUNNING,
  type RestoreMode,
  type RestoreRequest,
  type RestoreResult,
} from '../../hooks/useProvisioning';
import { Button } from '../Button';
import { timeBounds, toZonedInstant } from '../../utils/zonedInstant';
import { useTypedDate } from '../../hooks/useTypedDate';
import { serverErrorCode, serverErrorMessage } from '../../utils/serverError';
import { formatInstant, parseInstant, withLocalTimes } from '../../utils/instant';
import { useSdkKeys, type SdkKey } from '../../api/sdkKeys';
import { useProjectRoom, type ProjectRoom } from './useProjectRoom';
import { shownBackupId } from '../../utils/backupName';
import { NotRunningNote, notRunningSentence, type ProjectState } from './NotRunningNote';

type RestoreTone = 'pending' | 'ok' | 'error';

const TONE_CLASSES: Record<RestoreTone, string> = {
  pending: 'bg-blue-900/20 border-blue-500/30 text-blue-300',
  ok: 'bg-green-900/20 border-green-500/30 text-green-400',
  error: 'bg-red-900/20 border-red-500/30 text-red-400',
};

// What each phase a restore job reports means to the person waiting on it.
// Any other step is the platform's own business and is not shown.
const STEP_TEXT: Record<string, string> = {
  RESTORING_DATABASE: 'Restoring the database',
  SAFETY_BACKUP: 'Taking a backup of the current data first',
  STOPPING_WRITES: 'Closing the database. It is offline until the restore ends',
  REPLACING_DATABASE: 'Replacing the database; the project is offline until this finishes',
  CHECKING_DATABASE: 'Checking the restored database',
  ROLLING_BACK: 'The restore did not complete; putting the project back as it was',
};

export const inputClass =
  'w-full px-3 py-2 bg-bg-input border border-border-secondary rounded-lg text-text-primary text-sm';

// A started restore answers RUNNING and is polled to COMPLETED or FAILED.
function describeRestore(result: RestoreResult): { tone: RestoreTone; message: string } {
  const inPlace = result.mode === 'in_place';
  const step = result.currentStep ? STEP_TEXT[result.currentStep] : undefined;
  switch (result.status) {
    case RESTORE_RUNNING: {
      const started = inPlace ? 'Restore started.' : 'Restore started. The new project is being created.';
      return { tone: 'pending', message: step ? `${started} ${step}…` : started };
    }
    case 'COMPLETED':
      return {
        tone: 'ok',
        message: inPlace ? "Restore completed. This project's data has been restored." : 'Restore completed. The new project is ready.',
      };
    case 'FAILED':
      return { tone: 'error', message: `The restore failed: ${withLocalTimes(result.failureReason || 'no reason was recorded.')}` };
    default:
      return result.failureReason
        ? { tone: 'error', message: `The restore failed: ${withLocalTimes(result.failureReason)}` }
        : { tone: 'ok', message: result.message || 'Restore started.' };
  }
}

function RestoreResultPanel({ result }: { readonly result: RestoreResult }) {
  const { tone, message } = describeRestore(result);
  const newProject = result.mode === 'in_place' ? undefined : result.newProjectId ?? result.projectId;
  return (
    <output data-testid="restore-result" data-tone={tone} className={`block p-3 rounded-lg border text-sm ${TONE_CLASSES[tone]}`}>
      <p className="font-medium">{message}</p>
      {newProject && (
        <p className="mt-1 text-xs text-text-secondary">New project: <span className="font-mono text-text-primary">{newProject}</span></p>
      )}
    </output>
  );
}

interface Refusal {
  readonly message: string;
  readonly code?: string;
}

function RefusalPanel({ refusal, onReplaceInstead }: { readonly refusal: Refusal; readonly onReplaceInstead: () => void }) {
  return (
    <div role="alert" className={`p-3 rounded-lg border text-sm space-y-2 ${TONE_CLASSES.error}`}>
      <p>{refusal.message}</p>
      {refusal.code === RESTORE_LIMIT_CODE && (
        <Button size="sm" variant="secondary" onClick={onReplaceInstead}>
          Restore into this project instead
        </Button>
      )}
    </div>
  );
}

const IN_PLACE_HINT = 'Offline for a few minutes, no extra charge. Your current data is replaced; the address and apps stay the same.';
const NEW_PROJECT_HINT = 'No downtime. A new project with its own database, counted and charged like any other. Move your app over, then delete the old one. Changes made in the old database after the restore point are not in the new one.';

// A full plan, as the server's refusal says it (limitSentence), with support where that names a larger plan.
function newProjectRoom({ full, limit }: ProjectRoom): string {
  if (!full) return 'Needs a free project on your plan.';
  const allows = limit === 1 ? '1 project and it is' : `${limit} projects and they are`;
  return `Your plan allows ${allows} in use: restore into this project, delete one to free a slot, or write to support.`;
}

interface ModeChoiceProps {
  readonly mode: RestoreMode;
  readonly room: ProjectRoom;
  readonly onChange: (mode: RestoreMode) => void;
  // Said under "This project".
  readonly inPlaceNote?: ReactNode;
}

function ModeChoice({ mode, room, onChange, inPlaceNote }: ModeChoiceProps) {
  const option = (value: RestoreMode, label: string, hint: string) => (
    <label className="flex items-start gap-2 text-sm text-text-primary cursor-pointer">
      <input type="radio" name="restore-mode" value={value} checked={mode === value} onChange={() => onChange(value)} className="mt-1" />
      <span>
        {label}
        <span className="block text-xs text-text-secondary">{hint}</span>
      </span>
    </label>
  );
  return (
    <fieldset className="space-y-2">
      <legend className="text-xs text-text-secondary mb-1">Restore into</legend>
      {option('in_place', 'This project', IN_PLACE_HINT)}
      {inPlaceNote}
      {option('new_project', 'A new project', `${NEW_PROJECT_HINT} ${newProjectRoom(room)}`)}
    </fieldset>
  );
}

// The backup a restore with nothing chosen goes back to.
export interface LatestBackup {
  readonly id: string;
  readonly at: string;
}

export interface RestoreWindow {
  readonly earliest: string;
  readonly latest: string;
  // Stretches inside the window whose changes were not saved.
  readonly gaps?: readonly { readonly from: string; readonly to: string }[];
}

interface RestoreFormProps {
  readonly projectId: string;
  // A MySQL project restores to a time inside its backup window only (ADR 0041), a paused one up to its last moment.
  readonly engine?: 'mysql';
  readonly documentDb?: boolean;
  readonly restoreWindow?: RestoreWindow;
  // Where the choice starts; a new project unless said otherwise.
  readonly initialMode?: RestoreMode;
  // With a name, replacing this project's data needs that name typed instead of a tick.
  readonly confirmName?: string;
  // Restore from this backup rather than the latest or a time.
  readonly backupId?: string;
  // When that backup was taken.
  readonly backupAt?: string;
  // The newest completed backup; null when there is none, undefined while that is not known yet.
  readonly latestBackup?: LatestBackup | null;
  // The project's restore was interrupted: one started from this form is over, whatever its job still says.
  readonly interrupted?: boolean;
  // How the project stands now: one that does not run cannot be replaced.
  readonly project?: ProjectState;
}

// Says, before the click, which backup the restore goes back to.
function LatestBackupNote({ latest, inPlace }: { readonly latest: LatestBackup | null; readonly inPlace: boolean }) {
  if (latest === null) {
    return <p data-testid="restore-latest-none" role="alert" className="text-sm text-red-400">No completed backup of the database as it is now, so there is nothing to go back to. Take a backup first, restore to a time, or choose a backup from the list.</p>;
  }
  return (
    <p data-testid="restore-latest" className="text-sm text-text-primary">
      Goes back to the backup from {formatInstant(latest.at)} <span className="font-mono text-xs text-text-secondary">{shownBackupId(latest.id)}</span>.
      {inPlace ? ' Everything written after that time is lost.' : ' Changes made after that time are not in the copy.'}
    </p>
  );
}

// What leaving the time field blank does; not said when a chosen backup hides that field.
function TimeNote({ mysql, window }: { readonly mysql: boolean; readonly window?: RestoreWindow }) {
  if (mysql) return <MySQLWindowNote window={window} />;
  if (window) {
    return (
      <p data-testid="restore-window" className="text-sm text-text-secondary">
        This database is paused. The latest time it can be restored to is {withLocalTimes(window.latest)}. Leave the target time blank to restore the latest backup.
      </p>
    );
  }
  return (
    <p className="text-sm text-text-secondary">
      Leave the target time blank to restore the latest backup, or set a time for Point-in-Time Recovery (PITR).
    </p>
  );
}

function unsavedStretches(window: RestoreWindow): string {
  return (window.gaps ?? [])
    .map((gap) => ` Not restorable: after ${formatInstant(gap.from)} and before ${formatInstant(gap.to)}.`)
    .join('');
}

function MySQLWindowNote({ window }: { readonly window?: RestoreWindow }) {
  return (
    <p data-testid="restore-window" className="text-sm text-text-secondary">
      {window
        ? `Point-in-time within the backup window: ${formatInstant(window.earliest)} – ${formatInstant(window.latest)}.${unsavedStretches(window)} Leave the target time blank to restore the latest backup.`
        : 'No backup has completed yet, so there is nothing to restore.'}
    </p>
  );
}

interface TargetTimeProps {
  readonly time: ReturnType<typeof useTypedDate>;
  readonly mysql: boolean;
  readonly window?: RestoreWindow;
}

function TargetTimeField({ time, mysql, window }: TargetTimeProps) {
  const bounds = timeBounds(mysql, window);
  return (
    <div>
      <label htmlFor="restore-target-time" className="text-xs text-text-secondary block mb-1 flex items-center gap-1.5">
        <Clock className="w-3 h-3" />
        {mysql ? 'Target time — leave blank for the latest backup' : 'Target Time (PITR) — leave blank for latest backup'}
      </label>
      <input
        id="restore-target-time"
        type="datetime-local"
        step={1}
        {...time.field}
        className={inputClass}
        {...bounds}
      />
      {time.problem && <p id={time.problemId} role="alert" className="text-xs text-bad-text mt-1">{time.problem}</p>}
      {time.value !== '' && !mysql && !time.wrong && <p className="text-xs text-accent-primary-hover mt-1">Point-in-Time Recovery mode enabled</p>}
    </div>
  );
}

// How many API keys go is said once the list is read and every time in it and the restore point are known. A
// restore to `during`, a backup named by its start, brings back what came in until its end: some of them may stay.
function keysSentence(keys: readonly SdkKey[] | undefined, restorePoint: string | undefined, during: boolean): string {
  const point = parseInstant(restorePoint);
  if (!keys || Number.isNaN(point) || keys.some((key) => Number.isNaN(parseInstant(key.createdAt)))) return 'API keys made after the restore point are gone.';
  const lost = keys.filter((key) => parseInstant(key.createdAt) > point).length;
  if (lost === 0) return 'No API key was made after the restore point, so none is lost.';
  const upTo = during ? 'Up to ' : '';
  return lost === 1 ? `${upTo}1 API key made after the restore point is gone.` : `${upTo}${lost} API keys made after the restore point are gone.`;
}

// The time a restore goes back to, read while the box is drawn. A browser can hand over a year of more than four
// digits while somebody types; that is no time, so none is known and the box stays as it is.
function restorePointOf(typed: string, latest: string | undefined): string | undefined {
  try {
    return toZonedInstant(typed) ?? latest;
  } catch {
    return undefined;
  }
}

interface GoesBackProps {
  readonly projectId: string;
  readonly restorePoint?: string;
  // The restore point is a backup's start, and what came in while it ran comes back too.
  readonly during: boolean;
  // The switches of realtime are in the database, so they go back with it. MySQL has none, and a DocumentDB
  // project's live collections are kept outside the database: no restore changes them.
  readonly realtime: boolean;
}

// What a restore of this project takes back to the restore point, and what it does not (EXC-1292).
function GoesBackNote({ projectId, restorePoint, during, realtime }: GoesBackProps) {
  const list = useSdkKeys(projectId, { anew: true });
  // A list from before this box opened may miss a key made since, so it claims nothing.
  const keys = list.isSuccess && list.isFetchedAfterMount ? list.data : undefined;
  return (
    <div data-testid="restore-goes-back" className="text-sm text-text-secondary space-y-1">
      <p className="text-text-primary">{keysSentence(keys, restorePoint, during)}{realtime && ' Realtime is on for the tables it was on for then.'}</p>
      <p>Everyone using your app signs in again, and users deleted or passwords changed since the restore point come back as they were.</p>
      <p>Whether a user can sign in, and database logins you made with SQL, are as they were then too.</p>
      <p>API keys you revoked stay revoked.</p>
      <p>If you replaced a key since the restore point, make a new one after the restore.</p>
    </div>
  );
}

// Restores this project's backups into a new project, or into this project
// itself, which a plan with no free project slot can still do.
export function RestoreForm({ projectId, engine, documentDb = false, restoreWindow, initialMode = 'new_project', confirmName, backupId, backupAt, latestBackup, interrupted = false, project }: RestoreFormProps) {
  const mysql = engine === 'mysql';
  const restore = useRestoreFromBackup(projectId);
  const [mode, setMode] = useState<RestoreMode>(initialMode);
  const [typedName, setTypedName] = useState('');
  const [newProjectName, setNewProjectName] = useState('');
  const time = useTypedDate();
  const targetTime = time.value;
  const [confirmed, setConfirmed] = useState(false);
  const [refusal, setRefusal] = useState<Refusal | null>(null);

  const forget = restore.reset;
  useEffect(() => {
    if (interrupted) forget();
  }, [interrupted, forget]);

  const startedJobId = restore.data?.status === RESTORE_RUNNING ? restore.data.id : undefined;
  const restoreJob = useRestoreJob(projectId, startedJobId);
  const result = restoreJob.data ?? restore.data;
  const running = restore.isPending || result?.status === RESTORE_RUNNING;
  // A time that is only half typed is still a time: it never stands for the latest backup.
  const isPitr = !backupId && (time.half || targetTime !== '');
  const inPlace = mode === 'in_place';
  const room = useProjectRoom(projectId);
  const understood = confirmName === undefined ? confirmed : typedName !== '' && typedName === confirmName;
  // With no time and no backup chosen, the restore needs a completed backup to go back to.
  const leftToLatest = !backupId && !isPitr;
  const nothingToGoBackTo = leftToLatest && latestBackup === null;
  const ready = (inPlace ? understood : newProjectName.trim() !== '') && !nothingToGoBackTo && !time.wrong && !(inPlace && notRunningSentence(project));

  function chooseMode(next: RestoreMode) {
    setMode(next);
    setRefusal(null);
  }

  function submit() {
    setRefusal(null);
    const at = backupId ? undefined : toZonedInstant(targetTime);
    const base: RestoreRequest = inPlace ? { mode: 'in_place', confirmReplace: true, targetTime: at } : { newProjectName, targetTime: at };
    const request: RestoreRequest = backupId ? { ...base, backupId } : base;
    restore.mutate(request, {
      onError: (e: unknown) =>
        setRefusal({ message: withLocalTimes(serverErrorMessage(e, 'The restore was not started')), code: serverErrorCode(e) }),
    });
  }

  let label = isPitr ? 'Restore to Point in Time' : 'Restore Latest Backup';
  if (inPlace) label = "Replace this project's data";
  if (restore.isPending) label = 'Starting the restore…';
  else if (running) label = 'Restore running…';

  return (
    <div className="max-w-lg space-y-5">
      {!backupId && <TimeNote mysql={mysql} window={restoreWindow} />}

      <div className="space-y-4">
        <ModeChoice mode={mode} room={room} onChange={chooseMode}
          inPlaceNote={project && notRunningSentence(project) && <NotRunningNote projectId={projectId} project={project} />} />

        {!inPlace && (
          <div>
            <label htmlFor="restore-new-name" className="text-xs text-text-secondary block mb-1">New project name *</label>
            <input
              id="restore-new-name"
              value={newProjectName}
              onChange={(e) => setNewProjectName(e.target.value)}
              placeholder="e.g. orders restored"
              className={inputClass}
            />
          </div>
        )}

        {!backupId && <TargetTimeField time={time} mysql={mysql} window={restoreWindow} />}
        {leftToLatest && latestBackup !== undefined && <LatestBackupNote latest={latestBackup} inPlace={inPlace} />}

        {inPlace && confirmName !== undefined && (
          <div>
            <label htmlFor="restore-confirm-name" className="text-xs text-text-secondary block mb-1">
              Type {confirmName} to confirm. This project&apos;s data is replaced with the data as it was at the restore point, and
              changes made after it are lost. A backup of the current data is taken first. The project is offline for a few minutes.
            </label>
            <input id="restore-confirm-name" value={typedName} onChange={(e) => setTypedName(e.target.value)} autoComplete="off" className={inputClass} />
          </div>
        )}

        {inPlace && confirmName === undefined && (
          <label className="flex items-start gap-2 text-sm text-text-primary">
            <input type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} className="mt-1" />
            <span>
              I understand: this project's data is replaced with the data as it was at the restore point, and changes
              made after it are lost. A backup of the current data is taken first. The project is offline for a few
              minutes.
            </span>
          </label>
        )}
      </div>

      {inPlace && <GoesBackNote projectId={projectId} realtime={!mysql && !documentDb} during={!mysql && Boolean(backupId)} restorePoint={backupId ? backupAt : restorePointOf(targetTime, isPitr ? undefined : latestBackup?.at)} />}

      {inPlace && (
        <p className="text-sm text-text-secondary">
          Visitors may see &quot;not found&quot; or &quot;being restored&quot; from the API until the restore is finished.
        </p>
      )}

      {refusal && <RefusalPanel refusal={refusal} onReplaceInstead={() => chooseMode('in_place')} />}
      {result && <RestoreResultPanel result={result} />}

      <Button variant={inPlace ? 'danger' : 'primary'} disabled={!ready || running || !projectId} onClick={submit}>
        <RotateCcw className="w-4 h-4 mr-2" />
        {label}
      </Button>
    </div>
  );
}

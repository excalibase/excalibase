import { useRef, useState } from 'react';
import { apiErrorMessage, getApp, keepAppPaused, lifecycleOutcome, resumeApp, useApps, useRefreshApps, type App } from '../../../api/apps';
import { roleReason, useProjectRole } from '../../../hooks/useProjectRole';
import { secondaryButton } from '../../containers/ContainerBits';

// A start is followed this long before the next one begins; a rollout may take longer and finishes by itself.
const FOLLOW_LIMIT_MS = 3 * 60_000;
const FOLLOW_EVERY_MS = 3000;

const STILL_STARTING = 'Still starting. Its own page shows how it ends.';

const isNamed = (app: App): boolean =>
  app.stoppedByDeletion === true && app.status !== 'ACTIVE' && app.status !== 'DELETING';
const isStillPaused = (app: App): boolean => app.stoppedByDeletion === true && app.status === 'PAUSED';

const STATES: Record<string, string> = { PAUSED: 'Paused', RESUMING: 'Starting', PAUSING: 'Pausing', FAILED: 'Failed' };

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// Somebody else may have chosen while the apps before this one started.
const CHOSEN_MEANWHILE = 'Left as it is: somebody started it or keeps it paused.';

// Starts one app with the call "Start app" makes and reads it until it says how that ended.
async function startOne(app: App, followMs: number, limitMs: number): Promise<string> {
  if (!isStillPaused(await getApp(app.projectId, app.id))) return CHOSEN_MEANWHILE;
  const { acceptedAt } = await resumeApp(app.projectId, app.id);
  const deadline = Date.now() + limitMs;
  while (Date.now() < deadline) {
    await wait(followMs);
    // A read that fails is tried again: the start goes on whether or not it can be read.
    const read = await getApp(app.projectId, app.id).catch(() => null);
    if (!read) continue;
    const outcome = lifecycleOutcome({ operation: 'resume', acceptedAt }, read);
    if (outcome.state === 'done') return 'Started';
    if (outcome.state === 'failed') return outcome.reason;
  }
  return STILL_STARTING;
}

interface Props {
  readonly projectId: string;
  readonly followMs?: number;
  readonly limitMs?: number;
}

// The apps a deletion that was undone left paused (EXC-1373). Nothing starts them but the person.
export function PausedByDeletionNotice({ projectId, followMs = FOLLOW_EVERY_MS, limitMs = FOLLOW_LIMIT_MS }: Props) {
  const apps = useApps(projectId);
  const refresh = useRefreshApps(projectId);
  const role = useProjectRole(projectId);
  const [answers, setAnswers] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  // busy disables the buttons a render late; a second quick press would run everything twice.
  const inFlight = useRef(false);

  const named = (apps.data ?? []).filter((app) => isNamed(app) || app.id in answers);
  const paused = named.filter(isStillPaused);
  if (named.length === 0) return null;
  // After a deletion that was given up the platform starts them, so nothing is promised then.
  const waitsForYou = paused.some((app) => app.leftForOwner === true);

  const forEach = async (working: string, act: (app: App) => Promise<string>, failed: string) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    const answer = (id: string, text: string) => setAnswers((held) => ({ ...held, [id]: text }));
    for (const app of paused) {
      answer(app.id, working);
      answer(app.id, await act(app).catch((err: unknown) => apiErrorMessage(err, failed)));
      await refresh();
    }
    inFlight.current = false;
    setBusy(false);
  };
  const startAll = () => forEach('Starting…', (app) => startOne(app, followMs, limitMs), 'It was not started');
  const keepAll = () => forEach('Keeping it paused…', async (app) => {
    await keepAppPaused(projectId, app.id);
    return 'Stays paused';
  }, 'It is still listed here');
  const refusal = roleReason(role, 'starting apps');

  return (
    <section aria-label="Apps paused by the deletion" data-testid="paused-by-deletion" className="mx-5 mt-3 space-y-2 rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-secondary">
      <p>These apps ran before the deletion.{waitsForYou && ' Those still paused start only when you start them.'}</p>
      <ul className="space-y-1">
        {named.map((app) => (
          <li key={app.id} className="break-words">
            <span className="font-medium text-text-primary">{app.name}</span>
            <output className="ml-2">{answers[app.id] ?? STATES[app.status] ?? app.status}</output>
          </li>
        ))}
      </ul>
      {refusal && <p>{refusal}</p>}
      {role.canDevelop && paused.length > 0 && (
        <div className="flex flex-wrap gap-2">
          <button type="button" onClick={() => { void startAll(); }} disabled={busy} className={secondaryButton}>Start them</button>
          <button type="button" onClick={() => { void keepAll(); }} disabled={busy} className={secondaryButton}>Keep them paused</button>
        </div>
      )}
    </section>
  );
}

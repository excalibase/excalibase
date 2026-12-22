import { useState } from 'react';
import { CalendarClock, Loader2 } from 'lucide-react';
import { useMaintenanceWindow, useSetMaintenanceWindow, type MaintenanceWindow } from '../api/maintenanceWindow';
import { useProjectRole } from '../hooks/useProjectRole';
import { serverErrorMessage } from '../utils/serverError';
import type { DatabaseInstance } from '../types';
import { COMPACT_INPUT_CLASS } from './ui/inputStyles';

const DAYS = ['monday', 'tuesday', 'wednesday', 'thursday', 'friday', 'saturday', 'sunday'];
const MAX_MINUTES = 24 * 60;

const capitalised = (word: string) => word.charAt(0).toUpperCase() + word.slice(1);

function splitWindow(window: string): { day: string; time: string } {
  const [day = 'sunday', time = '02:00'] = window.split(' ');
  return { day, time: time.padStart(5, '0') };
}

// The run time as the server gives it (UTC), and the same moment in the browser's zone.
function NextRun({ at }: { readonly at: string }) {
  const when = new Date(at);
  const utc = when.toLocaleString('en-GB', { timeZone: 'UTC', day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false });
  const local = when.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
  return (
    <p>
      Next run: <span className="text-text-primary font-medium">{utc} UTC</span>
      <span data-testid="maintenance-next-local"> ({local} your time)</span>
    </p>
  );
}

function Summary({ settings }: { readonly settings: MaintenanceWindow }) {
  const { day, time } = splitWindow(settings.window);
  const tooShortToRun = !!settings.windowTooShort && settings.autoMinorVersionUpgrade;
  return (
    <div className="space-y-1 text-xs text-text-secondary">
      <p>
        Automatic minor updates are{' '}
        <span className="text-text-primary font-medium">{settings.autoMinorVersionUpgrade ? 'on' : 'off'}</span>.
      </p>
      <p>
        Window: <span className="text-text-primary font-medium">{capitalised(day)} {time} UTC for {settings.durationMinutes} minutes</span>
      </p>
      {tooShortToRun && (
        <p data-testid="maintenance-too-short" className="text-amber-500">
          This window is too short to run an update. Lengthen it to at least {settings.minDurationMinutes ?? 1} minutes.
        </p>
      )}
      {settings.nextRunAt && settings.autoMinorVersionUpgrade
        ? <NextRun at={settings.nextRunAt} />
        : !tooShortToRun && <p>{noRunReason(settings.autoMinorVersionUpgrade)}</p>}
      {settings.lastSkip && (
        <p>
          Last left alone: {settings.lastSkip.reason} ({new Date(settings.lastSkip.at).toLocaleDateString()}).
        </p>
      )}
    </div>
  );
}

// Why Save is off, in plain words; null when the window can be saved.
function windowProblem(time: string, length: number, minMinutes: number): string | null {
  if (!/^\d{2}:\d{2}$/.test(time)) return 'Choose a start time.';
  if (!Number.isInteger(length)) return 'Length must be a whole number of minutes.';
  if (length < minMinutes) return `A window needs at least ${minMinutes} minutes, so an update and its rollback fit.`;
  if (length > MAX_MINUTES) return `A window can be at most ${MAX_MINUTES} minutes.`;
  return null;
}

function Editor({ projectId, settings }: { readonly projectId: string; readonly settings: MaintenanceWindow }) {
  const save = useSetMaintenanceWindow(projectId);
  const start = splitWindow(settings.window);
  const [day, setDay] = useState(start.day);
  const [time, setTime] = useState(start.time);
  const [minutes, setMinutes] = useState(String(settings.durationMinutes));
  const [on, setOn] = useState(settings.autoMinorVersionUpgrade);
  const length = Number(minutes);
  const minMinutes = settings.minDurationMinutes ?? 1;
  const problem = windowProblem(time, length, minMinutes);

  return (
    <form
      className="mt-3 flex flex-wrap items-end gap-3 text-xs text-text-secondary"
      onSubmit={(event) => {
        event.preventDefault();
        save.mutate({ window: `${day} ${time}`, durationMinutes: length, autoMinorVersionUpgrade: on });
      }}
    >
      <label className="flex items-center gap-2">
        <input type="checkbox" checked={on} onChange={(event) => setOn(event.target.checked)} />
        <span>Automatic minor updates</span>
      </label>
      <label className="flex flex-col gap-1">
        <span>Day</span>
        <select value={day} onChange={(event) => setDay(event.target.value)} className={COMPACT_INPUT_CLASS}>
          {DAYS.map((name) => <option key={name} value={name}>{capitalised(name)}</option>)}
        </select>
      </label>
      <label className="flex flex-col gap-1">
        <span>Start time (UTC)</span>
        <input type="time" value={time} onChange={(event) => setTime(event.target.value)} className={COMPACT_INPUT_CLASS} />
      </label>
      <label className="flex flex-col gap-1">
        <span>Length (minutes)</span>
        <input type="number" min={minMinutes} max={MAX_MINUTES} value={minutes} onChange={(event) => setMinutes(event.target.value)} className={`${COMPACT_INPUT_CLASS} w-24`} />
      </label>
      <button
        type="submit"
        disabled={problem !== null || save.isPending}
        aria-describedby={problem ? 'maintenance-problem' : undefined}
        className="px-3 py-1.5 bg-accent-primary hover:opacity-90 text-white text-xs font-medium rounded-lg disabled:opacity-50 disabled:cursor-not-allowed"
      >
        Save
      </button>
      {problem && <p id="maintenance-problem" data-testid="maintenance-problem" className="w-full text-color-error">{problem}</p>}
      {save.isError && <p className="w-full text-color-error">{serverErrorMessage(save.error, 'The window was not saved')}</p>}
    </form>
  );
}

function noRunReason(optedIn: boolean): string {
  if (optedIn) return 'No update is planned until the database is running.';
  return 'No update is planned while automatic updates are off.';
}

// MaintenanceCard shows when the automatic minor updates may restart this
// database and, for an Admin, lets them move the window or switch it off (EXC-751).
export function MaintenanceCard({ project }: { readonly project: DatabaseInstance }) {
  const settings = useMaintenanceWindow(project.projectId);
  const { canAdmin, isLoading } = useProjectRole(project.projectId);
  const ready = settings.data && !isLoading;

  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4" data-testid="maintenance-card">
      <h4 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-2">
        <CalendarClock className="w-4 h-4" /> Maintenance
      </h4>
      {(settings.isLoading || isLoading) && <Loader2 className="w-4 h-4 animate-spin" />}
      {settings.isError && <p className="text-xs text-color-error">{serverErrorMessage(settings.error, 'The maintenance window could not be read')}</p>}
      {settings.data && <Summary settings={settings.data} />}
      {ready && canAdmin && <Editor key={`${settings.data.window}|${settings.data.durationMinutes}|${settings.data.autoMinorVersionUpgrade}`} projectId={project.projectId} settings={settings.data} />}
      {ready && !canAdmin && <p className="mt-3 text-xs text-text-tertiary">Only an Admin can change the maintenance window.</p>}
    </div>
  );
}

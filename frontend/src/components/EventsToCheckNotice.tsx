import type { DatabaseInstance } from '../types';
import { CopyButton } from './services/v2/connect/CopyRow';

// The scheduled events off since the last restore, each with the statement that switches it on.
export function EventsToCheckNotice({ project }: { readonly project: DatabaseInstance }) {
  const events = project.eventsToCheck ?? [];
  if (events.length === 0) return null;
  return (
    <div className="space-y-2 rounded-lg border border-border-primary bg-bg-secondary px-4 py-3 text-sm text-text-primary break-words" data-testid="events-to-check">
      <p className="font-medium">These scheduled events are off since the last restore. Switch on the ones you need.</p>
      <p className="text-text-secondary">
        Run a statement signed in as the user named after DEFINER; it needs only the EVENT right on that database.
        To run it as another user, leave out the DEFINER part: the event then belongs to that user and runs with their rights.
      </p>
      <p className="text-text-secondary">
        An event you had off yourself before the backup is listed too. An event leaves this list shortly after you switch
        it on, switch it off with DISABLE in place of ENABLE, or drop it.
      </p>
      <ul className="max-h-96 space-y-3 overflow-y-auto">
        {events.map((event, index) => (
          <li key={`${index}:${event.name}`} className="space-y-1">
            <p className="font-mono whitespace-pre-wrap break-all">{event.name}</p>
            {event.runsAtOnce && <p className="font-medium">One-time event and its time is past: switching it on runs it at once.</p>}
            {event.switchOn ? (
              <div className="flex items-start gap-2 max-md:flex-wrap">
                <code className="min-w-0 flex-1 whitespace-pre-wrap break-all rounded-md border border-border-secondary bg-bg-input px-2 py-1.5">{event.switchOn}</code>
                <CopyButton value={event.switchOn} label={`Copy the statement for ${event.name}`} />
              </div>
            ) : (
              <p>MySQL names no user it runs as, so there is no statement to copy.</p>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

import { useId, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import type { App } from '../../../../api/apps';
import { databasesOf, isLeaving, readsDatabase, useProjectApps } from '../../../../api/projectDatabases';
import { containerOfDatabase, useProjectContainers } from '../../../../api/projectContainers';
import { useInstances } from '../../../../hooks/useProvisioning';
import type { DatabaseInstance } from '../../../../types';
import { STILL_COUNTS } from '../../../../utils/pausedSentence';
import { ConfirmModal } from '../../../ui/ConfirmModal';

// What a pause of the database does, in one place: Settings and the database panel both say it.
const GOES_DOWN = [
  'Every connection to the database',
  'The GraphQL and REST API',
  'Apps in this project that use DATABASE_URL will fail until you resume',
  'Scheduled backups and scheduled functions do not run while paused',
];
const STAYS = ['All data and existing backups', 'Your keys, users and settings', 'Other services in the project'];

function List({ title, items }: { readonly title: string; readonly items: readonly string[] }) {
  const titleId = useId();
  return (
    <div>
      <p id={titleId} className="text-xs font-semibold uppercase tracking-wide text-text-tertiary">{title}</p>
      <ul aria-labelledby={titleId} className="mt-1 list-disc space-y-0.5 pl-5 text-sm text-text-secondary">
        {items.map((item) => <li key={item}>{item}</li>)}
      </ul>
    </div>
  );
}

export function PauseEffects() {
  return (
    <div className="grid gap-4 sm:grid-cols-2">
      <List title="What goes down" items={GOES_DOWN} />
      <div className="space-y-4">
        <List title="What stays" items={STAYS} />
        <List title="What still counts in your usage" items={STILL_COUNTS} />
      </div>
    </div>
  );
}

interface RunningApps {
  // The running apps whose variables read this database, and the running ones that do not.
  readonly reading: readonly App[];
  readonly others: readonly App[];
  // The database's name when the project has more than one.
  readonly name?: string;
}

const RUNNING = new Set(['ACTIVE', 'RESUMING']);

const readsAny = (app: App): boolean => app.env.some(({ kind, reference }) => kind === 'reference' && reference?.sourceKind === 'database');

function useRunningApps({ projectId, kind }: DatabaseInstance): RunningApps | 'loading' | 'unread' {
  const list = useProjectContainers();
  const instances = useInstances();
  const services = containerOfDatabase(list.containers, projectId)?.services ?? [];
  const databaseIds = services.filter((service) => service.kind === 'database' && !isLeaving(service.status)).map(({ id }) => id);
  // A database in no project container has its own apps only.
  const apps = useProjectApps(databaseIds.length > 0 ? services : [{ kind: 'database', id: projectId, name: '', status: '' }], instances, list.loaded);
  // Which database an app reads only matters, and is only known from the instances, where there are several.
  const several = databaseIds.length > 1;
  if (list.error || apps.isError || apps.unread.length > 0 || (several && instances.isError)) return 'unread';
  if (!list.loaded || !apps.data || (several && !instances.data)) return 'loading';
  const databases = several ? databasesOf(services, instances.data ?? []) : [];
  const self = databases.length > 1 ? databases.find(({ id }) => id === projectId) : undefined;
  const running = apps.data.filter((app) => RUNNING.has(app.status) && app.replicas !== 0);
  // No variable names a read replica, so no app is known to use one.
  const reads = (app: App) => kind !== 'READ_REPLICA' && (self ? readsDatabase(databases, app, self.id) : readsAny(app));
  return { reading: running.filter(reads), others: running.filter((app) => !reads(app)), name: self?.name };
}

function AppLinks({ title, note, apps }: { readonly title: string; readonly note?: string; readonly apps: readonly App[] }) {
  const titleId = useId();
  if (apps.length === 0) return null;
  return (
    <div>
      <p id={titleId} className="font-medium text-text-primary">{title}</p>
      {note && <p>{note}</p>}
      <ul aria-labelledby={titleId} className="mt-1 list-disc space-y-0.5 pl-5">
        {apps.map((app) => (
          <li key={app.id} className="break-words">
            <Link to={`/project/${encodeURIComponent(app.projectId)}?service=app:${encodeURIComponent(app.id)}`} className="text-accent-primary-hover underline">{app.name}</Link>
          </li>
        ))}
      </ul>
    </div>
  );
}

const ORDER = 'Best order: pause the apps that use it first, then the database. Visitors then see a page that says the app is paused. To come back, resume the database first, then start the apps.';

function AppsToPause({ project }: { readonly project: DatabaseInstance }) {
  const apps = useRunningApps(project);
  const say = (children: ReactNode) => <div data-testid="pause-apps" className="space-y-3 text-sm text-text-secondary">{children}</div>;
  if (apps === 'loading') return say(<output>Looking up the running apps…</output>);
  if (apps === 'unread') {
    return say(<p>The apps of this project could not be read just now. Those that use this database fail until you resume, and pausing it does not stop them.</p>);
  }
  const { reading, others, name } = apps;
  return say(
    <>
      {name && <p>Only the database {name} is paused. The other databases of this project keep running.</p>}
      {reading.length + others.length === 0 && <p>No app of this project is running.</p>}
      <div className="max-h-[35vh] space-y-3 overflow-y-auto">
        <AppLinks title="These apps use it and will fail until you resume" apps={reading} />
        <AppLinks title="These apps have no variable from it" note={`They keep working unless they use its API, or its address was typed in by hand.${name ? ' An app whose variables were changed still uses the old ones until its next deploy.' : ''}`} apps={others} />
      </div>
      {reading.length > 0 && <p>{ORDER}</p>}
      {reading.length + others.length > 0 && <p>Pausing the database does not stop an app: each one counts in your usage until you pause it.</p>}
    </>,
  );
}

interface PauseQuestionProps {
  readonly project: DatabaseInstance;
  readonly open: boolean;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
}

// Asked before every pause. The apps are read when it opens, and an unread list never holds the pause back.
export function PauseQuestion({ project, open, onClose, onConfirm }: PauseQuestionProps) {
  return (
    <ConfirmModal
      open={open}
      onClose={onClose}
      onConfirm={onConfirm}
      title="Pause this database?"
      message="Connections and the API stop until you resume. A backup is taken first and your data is kept."
      confirmLabel="Yes, pause"
      focusCancel
    >
      <AppsToPause project={project} />
    </ConfirmModal>
  );
}

import type { ComponentType } from 'react';
import { lazyPart } from '../../../../utils/lazyPart';
import { Link, useSearchParams } from 'react-router-dom';
import { DatabaseRequired } from '../../../DatabaseRequired';
import { DatabaseRunning } from '../../../DatabaseRunning';
import { LazyPart } from '../../../ui/v2/LazyPart';
import { cn } from '../../../../utils/cn';
import { mayLeave } from '../../../../stores/held-secret';
import type { DatabaseInstance } from '../../../../types';
import { MORE_VIEWS, moreEntries, moreSearch, parseMoreView, type MoreGroup, type MoreView } from './moreModel';
import { ListLoading } from './MoreParts';

type ViewProps = { readonly project: DatabaseInstance };

const named = <K extends string>(load: () => Promise<Record<K, ComponentType<ViewProps>>>, name: K) =>
  lazyPart(() => load().then((m) => m[name]));

const VIEWS: Readonly<Record<MoreView, ComponentType<ViewProps>>> = {
  indexes: named(() => import('./IndexesView'), 'IndexesView'),
  functions: named(() => import('./FunctionsView'), 'FunctionsView'),
  triggers: named(() => import('./TriggersView'), 'TriggersView'),
  types: named(() => import('./TypesView'), 'TypesView'),
  extensions: named(() => import('./ExtensionsView'), 'ExtensionsView'),
  roles: named(() => import('./RolesView'), 'RolesView'),
  rls: named(() => import('./PoliciesView'), 'PoliciesView'),
  'mongo-users': named(() => import('./MongoUsersView'), 'MongoUsersView'),
  documents: named(() => import('./DocumentsView'), 'DocumentsView'),
  migrations: named(() => import('./MigrationsView'), 'MigrationsView'),
  snapshots: named(() => import('./SnapshotsView'), 'SnapshotsView'),
  advisors: named(() => import('./AdvisorsView'), 'AdvisorsView'),
};

const GROUPS: readonly MoreGroup[] = ['Structure', 'Access', 'Operations'];

// The guards are the ones each page had on its own route: a MySQL project or one that is not running gets the same explanation here.
function Body({ project, view }: { readonly project: DatabaseInstance; readonly view: MoreView }) {
  const entry = MORE_VIEWS.find((e) => e.key === view);
  const View = VIEWS[view];
  const page = <LazyPart key={view} fallback={<ListLoading />}><View project={project} /></LazyPart>;
  return <DatabaseRequired mysql={entry?.mysql ?? false}>{entry?.running ? <DatabaseRunning>{page}</DatabaseRunning> : page}</DatabaseRequired>;
}

// The database pages with no tab of their own, one click from the panel: structure, access and operations.
export function MoreTab({ project }: ViewProps) {
  const [params] = useSearchParams();
  const view = parseMoreView(params);
  const entries = moreEntries({ mysql: project.databaseType === 'MYSQL', documentDb: project.documentDb === true });
  return (
    <div className="flex flex-col gap-4">
      <nav aria-label="More database pages" className="flex flex-wrap gap-x-5 gap-y-2">
        {GROUPS.map((group) => {
          const items = entries.filter((e) => e.group === group);
          if (items.length === 0) return null;
          return (
            <div key={group} className="flex flex-wrap items-center gap-1">
              <span className="mr-1 text-[11px] font-semibold uppercase tracking-wide text-text-tertiary">{group}</span>
              {items.map((e) => (
                <Link key={e.key} to={{ search: moreSearch(params, e.key).toString() }} aria-current={e.key === view ? 'page' : undefined}
                  onClick={(event) => { if (e.key !== view && !mayLeave()) event.preventDefault(); }}
                  className={cn('rounded-full border px-3 py-1 text-xs', e.key === view ? 'border-purple-500 bg-purple-500/15 text-text-primary' : 'border-border-secondary text-text-secondary hover:text-text-primary')}>
                  {e.label}
                </Link>
              ))}
            </div>
          );
        })}
      </nav>
      <Body key={view} project={project} view={view} />
    </div>
  );
}

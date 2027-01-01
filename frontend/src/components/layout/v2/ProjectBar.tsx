import type { ReactNode } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { ChevronDown, Database } from 'lucide-react';
import { cn } from '../../../utils/cn';
import { GuardedLink } from '../../services/v2/GuardedLink';
import { mayLeave } from '../../../stores/held-secret';
import { useCurrentOrg, useMyProjects } from '../../../hooks/useMemberOrgs';
import { useInstance } from '../../../hooks/useProvisioning';
import { listedContainers, listedProjects } from '../../../utils/deletionState';
import { isMySQLProject } from '../../../utils/engine';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { projectPath } from '../ProjectSwitcher';
import { usePopup } from './TopBar';
import { ContainerBackLink, containerPath } from '../../containers/ContainerNav';
import { containerOfDatabase, useProjectContainers } from '../../../api/projectContainers';
import { useKnownSiblings } from '../../../api/projectDatabases';
import { useProjectPages, type Destination } from './useProjectPages';

// Org / Project ▾: the project list holds only projects of the person's own orgs.
export function ProjectCrumb() {
  const projectId = useRouteProjectId();
  const { org } = useCurrentOrg();
  const { data: projects } = useMyProjects();
  const { containers } = useProjectContainers();
  const siblings = useKnownSiblings(projectId);
  const container = containerOfDatabase(containers, projectId);
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const { open, setOpen, ref } = usePopup();
  const current = projects.find((p) => p.projectId === projectId);
  const projectName = current?.projectName?.trim() || projectId;
  // A project that holds several databases names the one open beside its id, so none is mistaken for a sibling.
  const name = siblings && siblings.others.length > 0 ? `${projectName} (database ${siblings.self.name})` : projectName;
  return (
    <nav aria-label="Breadcrumb" className="flex min-w-0 items-center gap-2 text-sm text-text-tertiary">
      {/* On a phone a third crumb does not fit: the container's link already leads up. */}
      <GuardedLink to="/instances" className={cn('hover:text-text-primary max-md:max-w-[35%] max-md:truncate', container && 'max-md:hidden')}>{org?.name ?? 'Organization'}</GuardedLink>
      <span aria-hidden="true" className={cn(container && 'max-md:hidden')}>/</span>
      <ContainerBackLink databaseId={projectId} separated />
      <div ref={ref} className="relative min-w-0">
        <button type="button" aria-haspopup="listbox" aria-expanded={open} aria-label={`Project: ${name}`} onClick={() => setOpen(!open)}
          className="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-border-primary bg-bg-secondary px-3 min-h-9 text-text-primary">
          <Database className="w-4 h-4 flex-shrink-0 text-purple-400" aria-hidden="true" /> <span className="max-md:truncate">{name}</span> <ChevronDown className="w-3.5 h-3.5 flex-shrink-0" aria-hidden="true" />
        </button>
        {open && (
          <ul role="listbox" aria-label="Projects" className="absolute left-0 top-full z-30 mt-1 w-64 max-h-72 overflow-y-auto rounded-xl border border-border-primary bg-surface-card p-1 shadow-lg max-md:fixed max-md:left-3 max-md:top-14">
            {listedProjects(projects).map((p) => (
              <li key={p.projectId} role="option" aria-selected={p.projectId === projectId} tabIndex={0}
                onClick={() => { setOpen(false); if (mayLeave()) navigate(projectPath(pathname, projectId, p.projectId)); }}
                onKeyDown={(e) => { if (e.key === 'Enter') { setOpen(false); if (mayLeave()) navigate(projectPath(pathname, projectId, p.projectId)); } }}
                className="cursor-pointer truncate rounded-lg px-3 py-2 text-sm text-text-secondary hover:bg-surface-hover hover:text-text-primary">
                {p.projectName?.trim() || p.projectId}
              </li>
            ))}
            {listedContainers(containers).map((container) => (
              <li key={container.id} role="option" aria-selected={false} tabIndex={0} aria-label={`Project container: ${container.name}`}
                onClick={() => { setOpen(false); if (mayLeave()) navigate(containerPath(container)); }}
                onKeyDown={(e) => { if (e.key === 'Enter') { setOpen(false); if (mayLeave()) navigate(containerPath(container)); } }}
                className="cursor-pointer truncate rounded-lg px-3 py-2 text-sm text-text-secondary hover:bg-surface-hover hover:text-text-primary">
                {container.name} <span className="text-xs text-text-tertiary">project container</span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </nav>
  );
}

interface Tab {
  readonly label: string;
  readonly to: string;
  // Served only by a project with a Postgres database.
  readonly postgres?: boolean;
  // Left out of a phone's row, which holds four; the phone's menu lists every page.
  readonly wideOnly?: boolean;
  // Sections of the project navigation listed in a second row while one of their pages is open.
  readonly sections?: readonly string[];
}

// The project's own pages. What one service has (data, backups, metrics) is in its panel.
const TABS: readonly Tab[] = [
  { label: 'Services', to: '' },
  { label: 'Shared variables', to: 'variables' },
  // Logs of every service of the project, not only the database's: the page the Logs tab of a panel cannot replace.
  { label: 'Logs', to: 'monitoring/logs', sections: ['monitoring'] },
  { label: 'Authentication', to: 'auth/users', postgres: true, wideOnly: true, sections: ['auth'] },
  { label: 'Realtime', to: 'realtime', postgres: true, wideOnly: true },
  { label: 'AI Tools', to: 'ai-tools', wideOnly: true },
  { label: 'Settings', to: 'settings', sections: ['settings', 'api-keys'] },
];

// Where a page of the project sits among the tabs; pages with no tab keep none selected.
export function activeTab(pathname: string, projectId: string): string | undefined {
  const rest = pathname.replace(`/project/${projectId}`, '').replace(/^\//, '');
  return TABS.find((t) => (t.to === '' ? rest === '' : rest === t.to || rest.startsWith(`${t.to}/`)))?.to;
}

function tabPath(projectId: string, to: string): string {
  return to ? `/project/${projectId}/${to}` : `/project/${projectId}`;
}

function currentMark(active: boolean, exact: boolean): 'page' | 'true' | undefined {
  if (!active) return undefined;
  return exact ? 'page' : 'true';
}

const sectionOf = (page: Destination) => page.key.split(':')[0];

// The pages beside the open one. Without this row they would have no link on a computer, only the search.
function useSiblingPages(projectId: string, pathname: string) {
  const pages = useProjectPages(projectId);
  const open = pages.find((page) => page.key !== 'home:' && `${pathname}/`.startsWith(`${page.to}/`));
  const tab = open && TABS.find((t) => t.sections?.includes(sectionOf(open)));
  const siblings = (tab?.sections ?? []).flatMap((section) => pages.filter((page) => sectionOf(page) === section));
  return { tab, siblings };
}

function SiblingRow({ name, siblings, pathname }: { readonly name: string; readonly siblings: readonly Destination[]; readonly pathname: string }) {
  return (
    <nav aria-label={`${name} pages`} className="flex flex-shrink-0 flex-wrap gap-1 border-b border-border-primary bg-surface-card px-4 max-md:hidden">
      {siblings.map((page) => {
        const here = pathname.replace(/\/$/, '') === page.to;
        return (
          <GuardedLink key={page.key} to={page.to} aria-current={here ? 'page' : undefined}
            className={cn('whitespace-nowrap px-3 py-2 text-xs', here ? 'font-medium text-text-primary' : 'text-text-secondary hover:text-text-primary')}>
            {page.label.split(': ').at(-1)}
          </GuardedLink>
        );
      })}
    </nav>
  );
}

// On a phone the menu button leads the same row, so the header stays two rows high.
export function ProjectTabs({ leading }: { readonly leading?: ReactNode }) {
  const projectId = useRouteProjectId();
  const { pathname } = useLocation();
  const { tab: parent, siblings } = useSiblingPages(projectId, pathname);
  const active = activeTab(pathname, projectId) ?? parent?.to;
  const exact = activeTab(pathname, projectId) !== undefined;
  // Nothing is offered before the project says what it has.
  const { data: project } = useInstance(projectId);
  const postgres = project !== undefined && !project.noDatabase && !isMySQLProject(project);
  return (
    <>
      <div className="flex flex-shrink-0 items-center border-b border-border-primary bg-surface-card max-md:pl-1">
        {leading}
        <nav aria-label="Project" className="flex min-w-0 flex-1 flex-wrap gap-1 px-4 max-md:flex-nowrap max-md:gap-0 max-md:overflow-x-auto max-md:px-0">
          {TABS.filter((tab) => !tab.postgres || postgres).map((tab) => (
            <GuardedLink key={tab.label} to={tabPath(projectId, tab.to)} aria-current={currentMark(active === tab.to, exact)}
              className={cn('whitespace-nowrap border-b-2 px-3 py-3 text-sm max-md:px-2', active === tab.to ? 'border-purple-500 text-text-primary' : 'border-transparent text-text-secondary hover:text-text-primary', tab.wideOnly && 'max-md:hidden')}>
              {tab.label}
            </GuardedLink>
          ))}
        </nav>
      </div>
      {parent && siblings.length > 1 && <SiblingRow name={parent.label} siblings={siblings} pathname={pathname} />}
    </>
  );
}

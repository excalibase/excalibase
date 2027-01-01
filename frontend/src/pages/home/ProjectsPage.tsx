import { Fragment } from 'react';
import { useMemo } from 'react';
import { Link } from 'react-router-dom';
import { Plus } from 'lucide-react';
import { DataTable, type Column, type FilterDef } from '../../components/ui/DataTable';
import { ProjectNameCell } from '../../components/shared/ProjectNameCell';
import { planLabel, useCurrentOrg, useMyProjects } from '../../hooks/useMemberOrgs';
import { useDocumentTitle } from '../../hooks/useDocumentTitle';
import { cn } from '../../utils/cn';
import { containsLabel, lastUsedAt, projectStatus, relativeTime, rowAction, servicesOf, type ProjectServices, type ProjectStatus, type Tone } from './model';
import { ResumeButton } from './ResumeButton';
import { BetaMark } from '../../components/ui/v2/BetaMark';
import { isAddingDatabase, isMySQLProject } from '../../utils/engine';
import { RestoreInterruptedNotice } from '../../components/shared/RestoreInterrupted';
import { isRestoreInterrupted } from '../../utils/restoreState';
import { useProjectServices, type LoadedServices } from './useHomeData';
import type { DatabaseInstance } from '../../types';
import { ContainerLinks, containerPath } from '../../components/containers/ContainerNav';
import { useMayCreateProject } from '../../hooks/useMayCreateProject';
import { useProjectGate } from '../../hooks/useProjectGate';
import { containerOfDatabase, useProjectContainers, type ProjectContainer } from '../../api/projectContainers';
import { formatInstant, parseInstant } from '../../utils/instant';
import { listedProjects } from '../../utils/deletionState';
import { STILL_COUNTS_SENTENCE } from '../../utils/pausedSentence';
import { PAGE_CONTAINER_CLASS, PAGE_TITLE_CLASS } from '../../components/ui/v2/pageStyles';
import { APPS_STAGE, MYSQL_STAGE, type Stage } from '../../utils/stage';

interface ProjectRow {
  project: DatabaseInstance;
  services: ProjectServices;
  status: ProjectStatus;
  contains: string;
  lastUsed: number | null;
}

const TONE: Record<Tone, string> = { green: 'text-green-400', amber: 'text-amber-400', red: 'text-red-400', blue: 'text-blue-400', neutral: 'text-text-secondary' };
const ACTION = 'text-purple-400 hover:underline focus-visible:underline';

const nameOf = (row: ProjectRow) => row.project.projectName?.trim() || row.project.projectId;

export function buildRows(projects: readonly DatabaseInstance[], services: (projectId: string) => ProjectServices): ProjectRow[] {
  return projects
    .map((project) => {
      const known = services(project.projectId);
      return { project, services: known, status: projectStatus(project, known), contains: containsLabel(project, known), lastUsed: lastUsedAt(project) };
    })
    .sort((a, b) => (b.lastUsed ?? 0) - (a.lastUsed ?? 0) || parseInstant(b.project.createdAt) - parseInstant(a.project.createdAt));
}

// With project containers on, the container that holds the database, linked to its page.
function containerColumn(containers: readonly ProjectContainer[]): Column<ProjectRow> {
  const holder = (row: ProjectRow) => containerOfDatabase(containers, row.project.projectId);
  return {
    id: 'container', header: 'Container', sortValue: (row) => holder(row)?.name ?? '',
    cell: (row) => {
      const container = holder(row);
      return container
        ? <Link to={containerPath(container)} className="hover:underline">{container.name}</Link>
        : <span className="text-text-secondary">—</span>;
    },
  };
}

// MySQL and Apps have a stage: the part of what a project contains that names one of them is marked.
const APPS_PART = /^\d+ apps?$/;

function Contains({ row }: { readonly row: ProjectRow }) {
  const mysql = !row.project.noDatabase && isMySQLProject(row.project);
  const stageOf = (part: string, index: number): Stage | undefined => {
    // The database is named first, so a MySQL one is the first part.
    if (mysql && index === 0) return MYSQL_STAGE.stage;
    return APPS_PART.test(part) ? APPS_STAGE.stage : undefined;
  };
  const parts = row.contains.split(' + ').map((part, index) => ({ part, stage: stageOf(part, index) }));
  if (parts.every(({ stage }) => !stage)) return row.contains;
  return (
    <span>
      {parts.map(({ part, stage }, index) => (
        <Fragment key={part}>{index > 0 && ' + '}{part}{stage && <>{' '}<BetaMark stage={stage} /></>}</Fragment>
      ))}
    </span>
  );
}

function columns(now: Date, containers: readonly ProjectContainer[] | undefined): Column<ProjectRow>[] {
  return [
    {
      id: 'project', header: 'Project', locked: true,
      text: (row) => `${nameOf(row)} ${row.project.projectId}`,
      sortValue: nameOf,
      cell: (row) => (
        <Link to={`/project/${row.project.projectId}`} className="hover:underline">
          <ProjectNameCell projectId={row.project.projectId} projectName={row.project.projectName} />
        </Link>
      ),
    },
    { id: 'contains', header: 'Contains', sortValue: (row) => row.contains, cell: (row) => <Contains row={row} /> },
    ...(containers ? [containerColumn(containers)] : []),
    { id: 'plan', header: 'Plan', sortValue: (row) => row.project.tier, cell: (row) => planLabel(row.project.tier) },
    {
      id: 'status', header: 'Status', sortValue: (row) => row.status.label,
      cell: (row) => <span className={cn('font-medium', TONE[row.status.tone])}>{row.status.label}</span>,
    },
    { id: 'created', header: 'Created', sortValue: (row) => parseInstant(row.project.createdAt), cell: (row) => <span className="text-text-secondary">{formatInstant(row.project.createdAt, 'date')}</span> },
    {
      id: 'used', header: 'Last used', sortValue: (row) => row.lastUsed,
      cell: (row) => <span className="text-text-secondary">{row.lastUsed === null ? '—' : relativeTime(row.lastUsed, now)}</span>,
    },
  ];
}

function RowLink({ row, to, label }: { readonly row: ProjectRow; readonly to: string; readonly label: string }) {
  return <Link to={to} aria-label={`${label} ${nameOf(row)}`} className={ACTION}>{label}</Link>;
}

// Someone who cannot cancel the deletion opens the project instead.
function CancelDeletionAction({ row, to, label }: { readonly row: ProjectRow; readonly to: string; readonly label: string }) {
  const { allowed } = useProjectGate(row.project.projectId, 'owner', 'cancelling the deletion');
  return <RowLink row={row} to={allowed ? to : `/project/${row.project.projectId}`} label={allowed ? label : 'Open'} />;
}

// An empty project is only opened by someone who cannot add to it.
function AddServiceAction({ row, to, label }: { readonly row: ProjectRow; readonly to: string; readonly label: string }) {
  const { allowed } = useProjectGate(row.project.projectId, 'developer', 'adding a service');
  return <RowLink row={row} to={to} label={allowed ? label : 'Open'} />;
}

function RowAction({ row }: { readonly row: ProjectRow }) {
  const action = rowAction(row.project, row.status);
  if (action.resumeProjectId) return <ResumeButton projectId={action.resumeProjectId} name={nameOf(row)} className={ACTION} />;
  if (row.status.key === 'deleting') return <CancelDeletionAction row={row} to={action.to ?? '/'} label={action.label} />;
  const Action = row.status.key === 'empty' ? AddServiceAction : RowLink;
  return <Action row={row} to={action.to ?? '/'} label={action.label} />;
}

const STATUS_OPTIONS = [
  { value: 'running', label: 'Running' }, { value: 'paused', label: 'Paused' }, { value: 'empty', label: 'No services yet' },
  { value: 'working', label: 'Changing' }, { value: 'failed', label: 'Failed' }, { value: 'deleting', label: 'Scheduled for deletion' },
];

const PLAN_OPTIONS = ['FREE', 'STANDARD', 'ENTERPRISE'].map((value) => ({ value, label: planLabel(value) }));

const FILTERS: FilterDef<ProjectRow>[] = [
  { id: 'status', label: 'Status', options: STATUS_OPTIONS, matches: (row, value) => row.status.key === value },
  { id: 'plan', label: 'Plan', options: PLAN_OPTIONS, matches: (row, value) => row.project.tier === value },
  {
    id: 'contains', label: 'Contains',
    options: [{ value: 'database', label: 'Database' }, { value: 'app', label: 'Apps' }, { value: 'site', label: 'Sites' }, { value: 'none', label: 'Nothing yet' }],
    matches: (row, value) => {
      if (value === 'database') return row.project.noDatabase !== true || isAddingDatabase(row.project);
      if (value === 'app') return (row.services.apps ?? 0) > 0;
      if (value === 'site') return (row.services.sites ?? 0) > 0;
      return row.contains === 'Empty project';
    },
  },
];

function failedLists(loaded: LoadedServices | undefined): ('apps' | 'sites')[] {
  return [...(loaded?.appsFailed ? ['apps' as const] : []), ...(loaded?.sitesFailed ? ['sites' as const] : [])];
}

const renderRowAction = (row: ProjectRow) => <RowAction row={row} />;

// The Projects page of the console layout: the projects of the org in the top bar.
export function ProjectsPage() {
  useDocumentTitle('Projects');
  const { org, isLoading: orgsLoading } = useCurrentOrg();
  const mayCreate = useMayCreateProject(org?.id, orgsLoading);
  const { data, isLoading, error, refetch } = useMyProjects();
  const projects = useMemo(() => listedProjects(org ? data.filter((p) => p.orgId === org.id) : data), [org, data]);
  const { byProject } = useProjectServices(projects);
  const rows = buildRows(projects, (id) => servicesOf(byProject.get(id)?.apps, byProject.get(id)?.sites, failedLists(byProject.get(id))));
  const { containers } = useProjectContainers();
  const tableColumns = useMemo(() => columns(new Date(), containers), [containers]);

  return (
    <div className={PAGE_CONTAINER_CLASS} data-testid="projects-page">
      <div className="flex flex-wrap items-center gap-3">
        <h1 className={PAGE_TITLE_CLASS}>Projects</h1>
        {!isLoading && !error && (
          <span className="text-sm text-text-secondary">{org ? `${org.name} · ` : ''}{projects.length} project{projects.length === 1 ? '' : 's'}</span>
        )}
        {mayCreate && (
          <Link to="/provision" className="ml-auto inline-flex items-center gap-1.5 rounded-lg bg-purple-600 px-3 min-h-9 text-sm font-medium text-white hover:bg-purple-500">
            <Plus className="h-4 w-4" aria-hidden="true" /> New project
          </Link>
        )}
      </div>
      <ContainerLinks />
      {projects.filter(isRestoreInterrupted).map((p) => (
        <RestoreInterruptedNotice key={p.projectId} project={p} name={p.projectName?.trim() || p.projectId} />
      ))}
      <DataTable
        label="Projects"
        columns={tableColumns}
        rows={rows}
        getRowId={(row) => row.project.projectId}
        isLoading={isLoading}
        error={error}
        onRetry={refetch}
        filters={FILTERS}
        rowActions={renderRowAction}
        paging={{ mode: 'client', pageSize: 10 }}
        storageKey="projects-v2"
        emptyState={
          <div>
            <p>No projects yet.</p>
            {mayCreate && <Link to="/provision" className="mt-2 inline-block text-purple-400 hover:underline">Create your first project</Link>}
          </div>
        }
      />
      <p className="max-w-2xl text-sm text-text-secondary">
        A paused project keeps its data. {STILL_COUNTS_SENTENCE} Resume it from here or from its settings page. Deleting a project removes its services, backups and keys after a 7-day grace period, and asks you to type the project name first.
      </p>
    </div>
  );
}

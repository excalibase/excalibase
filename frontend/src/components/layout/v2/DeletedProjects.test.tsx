import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import type { ReactElement } from 'react';
import { Route, Routes } from 'react-router-dom';
import { CommandPalette } from './CommandPalette';
import { ProjectCrumb } from './ProjectBar';
import { ProjectSwitcher } from '../ProjectSwitcher';
import { OrgProjects } from '../../../pages/org/OrgProjects';
import { OrgDangerZone } from '../../../pages/org/OrgDangerZone';
import type { Org } from '../../../api/orgs';
import { mountWith, ORGS, project } from '../../../test/homeFixtures';

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
Element.prototype.scrollIntoView ??= () => {};

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

// EXC-1550: a project is listed while it can be brought back, and from the moment its removal begins it is not,
// with and without a failed step.
const STATES = { blog: {}, waiting: { status: 'PENDING_DELETION', deletionDueAt: '2126-12-08T12:00:00Z' }, going: { status: 'DELETING' }, stuck: { status: 'BACKUPS_PENDING_DELETE', deletionError: 'the deletion did not complete' } };
const PROJECTS = Object.entries(STATES).map(([id, extra]) => project(id, extra));
const CONTAINERS = PROJECTS.map(({ projectId, status }) => ({ id: `c-${projectId}`, orgId: 'org-1', name: `${projectId}-box`, status: 'ACTIVE', createdAt: '2026-10-01T00:00:00Z', services: [{ kind: 'database', id: projectId, name: 'main', status }] }));
const ORG = ORGS[0] as Org;

const show = (ui: ReactElement, route = '/project/blog') => mountWith({ projects: PROJECTS, containers: CONTAINERS }, (
  <Routes><Route path="/project/:projectId/*" element={ui} /></Routes>
), route);

beforeEach(() => vi.clearAllMocks());

describe('a project being removed is listed nowhere', () => {
  test('the search', async () => {
    show(<CommandPalette open onOpenChange={() => {}} />);
    expect(await screen.findByRole('option', { name: /^waiting-box/ })).toBeInTheDocument();
    expect(await screen.findByRole('option', { name: 'waiting' })).toBeInTheDocument();
    expect(screen.queryByText(/going|stuck/)).not.toBeInTheDocument();
  });

  test('the project list in the top bar', async () => {
    show(<ProjectCrumb />);
    await userEvent.click(await screen.findByRole('button', { name: 'Project: blog' }));
    const list = within(screen.getByRole('listbox', { name: 'Projects' }));
    expect(await list.findByRole('option', { name: 'waiting' })).toBeInTheDocument();
    expect(await list.findByRole('option', { name: 'Project container: waiting-box' })).toBeInTheDocument();
    expect(list.queryByText(/going|stuck/)).not.toBeInTheDocument();
  });

  test('the project switcher', async () => {
    show(<ProjectSwitcher />);
    await userEvent.click(screen.getByTestId('project-switcher'));
    expect(await screen.findByRole('button', { name: /^waiting/ })).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Project container: waiting-box' })).toBeInTheDocument();
    expect(screen.queryByText(/going|stuck/)).not.toBeInTheDocument();
  });

  test('the organization page', async () => {
    show(<OrgProjects org={ORG} canCreate={false} />);
    expect(await screen.findByRole('link', { name: /^waiting/ })).toHaveTextContent('Scheduled for deletion');
    expect(screen.getAllByRole('listitem')).toHaveLength(2);
    expect(screen.queryByText(/going|stuck/)).not.toBeInTheDocument();
  });
});

describe('what still names it', () => {
  test('its own page keeps its name in the top bar', async () => {
    mountWith({ projects: [project('p1', { projectName: 'shop', status: 'DELETING' })] }, (
      <Routes><Route path="/project/:projectId/*" element={<ProjectCrumb />} /></Routes>
    ), '/project/p1');
    expect(await screen.findByRole('button', { name: 'Project: shop' })).toBeInTheDocument();
  });

  test('an organization that cannot be deleted yet says for which projects it waits', async () => {
    show(<OrgDangerZone org={ORG} />);
    const waiting = await screen.findByTestId('org-delete-waiting');
    expect(screen.getByText('This organization cannot be deleted yet.')).toBeInTheDocument();
    for (const name of ['waiting', 'going', 'stuck']) expect(within(waiting).getByRole('link', { name })).toBeInTheDocument();
  });
});

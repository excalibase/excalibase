import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Route, Routes } from 'react-router-dom';
import { ProjectCrumb } from '../layout/v2/ProjectBar';
import { ProjectHeader } from '../layout/ProjectHeader';
import { ProjectsPage } from '../../pages/home/ProjectsPage';
import { InstancesPage } from '../../pages/InstancesPage';
import { api } from '../../api/client';
import { mountWith, project } from '../../test/homeFixtures';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

// EXC-943: with projectcontainers on, Studio's navigation reaches the container page; off, nothing changes.
const SHOP = { id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'org-1-prj-1', createdAt: '2026-12-01T00:00:00Z', services: [{ kind: 'database', id: 'db-1', name: 'main', status: 'ACTIVE' }] };
const PROJECTS = [project('db-1', { projectName: 'main' }), project('db-2', { projectName: 'other' })];
const ON = { projectcontainers: true };

const asked = (url: string) => vi.mocked(api.get).mock.calls.some(([called]) => called === url);

function onDatabasePage(ui: React.ReactElement, features: Record<string, boolean>, containers = [SHOP]) {
  return mountWith(
    { projects: PROJECTS, containers, features },
    <Routes><Route path="/project/:projectId/*" element={ui} /></Routes>,
    '/project/db-1/settings',
  );
}

beforeEach(() => vi.clearAllMocks());

describe('project list', () => {
  test('flag on, the studio_v2 list links each container to its page', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: ON }, <ProjectsPage />);
    const links = await screen.findByTestId('container-links');
    expect(within(links).getByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/prj-1');
  });

  test('flag on, the legacy list links each container to its page', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: { ...ON, studio_v2: false } }, <InstancesPage />);
    const links = await screen.findByTestId('container-links');
    expect(within(links).getByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/prj-1');
  });

  test('flag off, no container list and no call for one', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: { projectcontainers: false } }, <ProjectsPage />);
    expect(await screen.findByText('1–2 of 2')).toBeInTheDocument();
    expect(screen.queryByTestId('container-links')).not.toBeInTheDocument();
    expect(asked('/projects')).toBe(false);
  });
});

describe('studio_v2 breadcrumb and switcher', () => {
  test('a database page links back to its container', async () => {
    onDatabasePage(<ProjectCrumb />, ON);
    expect(await screen.findByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/prj-1');
  });

  test('a database outside every container shows no container link', async () => {
    mountWith({ projects: PROJECTS, containers: [{ ...SHOP, services: [] }], features: ON },
      <Routes><Route path="/project/:projectId/*" element={<ProjectCrumb />} /></Routes>, '/project/db-1');
    await screen.findByRole('navigation', { name: 'Breadcrumb' });
    await vi.waitFor(() => expect(asked('/projects')).toBe(true));
    expect(screen.queryByRole('link', { name: 'shop' })).not.toBeInTheDocument();
  });

  test('the switcher lists the containers beside the projects', async () => {
    onDatabasePage(<ProjectCrumb />, ON);
    await screen.findByRole('link', { name: 'shop' });
    await userEvent.click(screen.getByRole('button', { name: /^Project:/ }));
    const entry = await screen.findByRole('option', { name: 'Project container: shop' });
    expect(entry).toBeInTheDocument();
  });

  test('flag off changes nothing: no link, no container entry, no call', async () => {
    onDatabasePage(<ProjectCrumb />, { projectcontainers: false });
    await userEvent.click(await screen.findByRole('button', { name: /^Project:/ }));
    expect(await screen.findByRole('option', { name: 'main' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'shop' })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /Project container/ })).not.toBeInTheDocument();
    expect(asked('/projects')).toBe(false);
  });
});

describe('legacy breadcrumb and switcher', () => {
  test('a database page links back to its container', async () => {
    onDatabasePage(<ProjectHeader />, { ...ON, studio_v2: false });
    expect(await screen.findByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/prj-1');
  });

  test('the switcher lists the containers', async () => {
    onDatabasePage(<ProjectHeader />, { ...ON, studio_v2: false });
    await screen.findByRole('link', { name: 'shop' });
    await userEvent.click(screen.getByTestId('project-switcher'));
    expect(await screen.findByRole('button', { name: /Project container: shop/ })).toBeInTheDocument();
  });

  test('flag off changes nothing', async () => {
    onDatabasePage(<ProjectHeader />, { projectcontainers: false, studio_v2: false });
    await userEvent.click(await screen.findByTestId('project-switcher'));
    await screen.findByText('db-2');
    expect(screen.queryByRole('link', { name: 'shop' })).not.toBeInTheDocument();
    expect(screen.queryByText(/Project container/)).not.toBeInTheDocument();
    expect(asked('/projects')).toBe(false);
  });
});

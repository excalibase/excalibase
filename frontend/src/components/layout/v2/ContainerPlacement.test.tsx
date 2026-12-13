import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Route, Routes, useLocation } from 'react-router-dom';
import { SideNav } from './SideNav';
import { CommandPalette } from './CommandPalette';
import { ProjectsPage } from '../../../pages/home/ProjectsPage';
import { ProjectContainerPage } from '../../../pages/ProjectContainerPage';
import { api } from '../../../api/client';
import { mountWith, project } from '../../../test/homeFixtures';

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
Element.prototype.scrollIntoView ??= () => {};

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

// EXC-943: the studio_v2 shell places the project container page like v1 does.
const SHOP = { id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'org-1-prj-1', createdAt: '2026-12-01T00:00:00Z', services: [{ kind: 'database', id: 'db-1', name: 'main', status: 'ACTIVE' }] };
const PROJECTS = [project('db-1', { projectName: 'main' }), project('db-2', { projectName: 'other' })];
const ON = { projectcontainers: true };
const Where = () => <p data-testid="where">{useLocation().pathname}</p>;
const asked = (url: string) => vi.mocked(api.get).mock.calls.some(([called]) => called === url);

beforeEach(() => vi.clearAllMocks());

describe('left rail', () => {
  test('Projects stays selected on a project container page', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: ON }, <SideNav />, '/projects/prj-1');
    const link = await screen.findByRole('link', { name: 'Projects' });
    expect(link.className).toContain('bg-purple-500/10');
    expect(screen.getByRole('link', { name: 'Home' }).className).not.toContain('bg-purple-500/10');
  });

  test('Projects is not selected on an unrelated page', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: ON }, <SideNav />, '/usage');
    const link = await screen.findByRole('link', { name: 'Projects' });
    expect(link.className).not.toContain('bg-purple-500/10');
  });
});

describe('search palette', () => {
  const palette = () => <Routes><Route path="*" element={<><Where /><CommandPalette open onOpenChange={() => {}} /></>} /></Routes>;

  test('flag on, lists each container and opens its page', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: ON }, palette());
    const item = await screen.findByRole('option', { name: /shop/ });
    expect(item).toHaveTextContent('Project container');
    await userEvent.click(item);
    expect(screen.getByTestId('where')).toHaveTextContent('/projects/prj-1');
  });

  test('flag off, no container entry and no call for the list', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: { projectcontainers: false } }, palette());
    expect(await screen.findByRole('option', { name: /main/ })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /shop/ })).not.toBeInTheDocument();
    expect(asked('/projects')).toBe(false);
  });
});

describe('projects table', () => {
  test('flag on, each database names the container that holds it, linked to its page', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: ON }, <ProjectsPage />);
    await screen.findByText('1–2 of 2');
    const held = await waitFor(() => {
      const row = screen.getAllByRole('row').find((r) => r.textContent?.includes('db-1'));
      expect(within(row as HTMLElement).getByRole('link', { name: 'shop' })).toBeInTheDocument();
      return row as HTMLElement;
    });
    expect(within(held).getByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/prj-1');
    const loose = screen.getAllByRole('row').find((r) => r.textContent?.includes('db-2')) as HTMLElement;
    expect(within(loose).queryByRole('link', { name: 'shop' })).not.toBeInTheDocument();
  });

  test('flag off, no Container column', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: { projectcontainers: false } }, <ProjectsPage />);
    await screen.findByText('1–2 of 2');
    expect(screen.queryByRole('columnheader', { name: /Container/ })).not.toBeInTheDocument();
  });
});

describe('container page', () => {
  test('links back to the project list', async () => {
    mountWith({ projects: PROJECTS, containers: [SHOP], features: ON },
      <Routes><Route path="/projects/:projectId" element={<ProjectContainerPage />} /></Routes>, '/projects/prj-1');
    expect(await screen.findByRole('link', { name: /Projects/ })).toHaveAttribute('href', '/instances');
  });
});

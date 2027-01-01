import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import { HomePage } from './HomePage';
import { ProjectsPage } from './ProjectsPage';
import { api } from '../../api/client';
import { mountWith, project, type Backend } from '../../test/homeFixtures';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
});

const VIEWER = { orgRole: 'viewer', access: {} };
const DEVELOPER = { orgRole: 'developer', access: {} };
const REASON = 'You are a Viewer on this project. Adding apps and sites needs the Developer role or above.';

const home = (backend: Partial<Backend>) => mountWith({ projects: [project('p1')], ...backend }, <HomePage />);
const build = async () => within(await screen.findByRole('region', { name: 'Build something' }));
// The page has read the role and the org rights, so a control that is absent now stays absent.
const rightsRead = () => waitFor(() => {
  expect(api.get).toHaveBeenCalledWith('/orgs/org-1/my-access');
  expect(api.get).toHaveBeenCalledWith('/orgs');
});

describe('Home by role', () => {
  test('a Viewer is not offered to deploy, host or create, and is told why', async () => {
    home(VIEWER);
    const widget = await build();
    expect(await widget.findByText(REASON)).toBeInTheDocument();
    await rightsRead();
    expect(widget.getByRole('link', { name: /AI coding tool/ })).toBeInTheDocument();
    expect(widget.queryByRole('link', { name: /container image/ })).not.toBeInTheDocument();
    expect(widget.queryByRole('link', { name: /static site/ })).not.toBeInTheDocument();
    expect(widget.queryByRole('link', { name: /Postgres database/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /new project/i })).not.toBeInTheDocument();
  });

  test('a Developer gets apps and sites but not a new project', async () => {
    home(DEVELOPER);
    const widget = await build();
    expect(await widget.findByRole('link', { name: /container image/ })).toBeInTheDocument();
    expect(widget.getByRole('link', { name: /static site/ })).toBeInTheDocument();
    await rightsRead();
    expect(widget.queryByRole('link', { name: /Postgres database/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /new project/i })).not.toBeInTheDocument();
    expect(widget.queryByText(/role or above/)).not.toBeInTheDocument();
  });

  test('an Owner gets everything', async () => {
    home({});
    const widget = await build();
    expect(await widget.findByRole('link', { name: /container image/ })).toBeInTheDocument();
    expect(widget.getByRole('link', { name: /static site/ })).toBeInTheDocument();
    expect(await widget.findByRole('link', { name: /Postgres database/ })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /new project/i })).toBeInTheDocument();
  });

  test('an install without apps and sites gives a Viewer no reason about them', async () => {
    home({ ...VIEWER, config: { appHosting: false, sites: false } });
    const widget = await build();
    await widget.findByRole('link', { name: /AI coding tool/ });
    await rightsRead();
    expect(widget.queryByText(/role or above/)).not.toBeInTheDocument();
  });

  test('a Viewer with no project is not told to create one', async () => {
    home({ ...VIEWER, projects: [] });
    await screen.findByRole('region', { name: 'Health' });
    await rightsRead();
    expect(screen.queryByText(/create a project first/i)).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Build something' })).not.toBeInTheDocument();
  });

  test('a person in no organization keeps the way to the new project page, which says what to do', async () => {
    home({ orgs: [], projects: [] });
    expect(await screen.findByRole('link', { name: /new project/i })).toBeInTheDocument();
    expect(await screen.findByText(/create a project first/i)).toBeInTheDocument();
  });

  test('a Viewer is not offered Delete on a paused project', async () => {
    home({ ...VIEWER, projects: [project('p2', { projectName: 'shop', status: 'PAUSED' })] });
    const bar = await screen.findByRole('region', { name: 'Needs your attention' });
    await rightsRead();
    expect(within(bar).queryByRole('link', { name: 'Delete shop' })).not.toBeInTheDocument();
    expect(within(bar).queryByRole('button', { name: 'Resume shop' })).not.toBeInTheDocument();
  });
});

// EXC-1550: only an Owner can cancel a deletion.
describe('A project scheduled for deletion, for a Viewer', () => {
  const leaving = { ...VIEWER, projects: [project('p1', { projectName: 'shop', status: 'PENDING_DELETION', deletionDueAt: '2126-12-08T12:00:00Z' })] };

  test.each([['Home', <HomePage key="home" />], ['the Projects list', <ProjectsPage key="projects" />]])('%s opens it and does not offer to cancel the deletion', async (_name, page) => {
    mountWith(leaving, page);
    expect(await screen.findByRole('link', { name: 'Open shop' })).toHaveAttribute('href', '/project/p1');
    await rightsRead();
    expect(screen.queryByRole('link', { name: 'Cancel deletion shop' })).not.toBeInTheDocument();
  });
});

describe('Projects by role', () => {
  const list = (backend: Partial<Backend>) => mountWith({ projects: [project('p1', { projectName: 'shop', noDatabase: true })], ...backend }, <ProjectsPage />);

  test('a Viewer opens an empty project and is not offered to add to it or to create one', async () => {
    list(VIEWER);
    // The row says it is empty only once its services have been read.
    await waitFor(() => expect(within(screen.getByRole('row', { name: /shop/ })).getByText('No services yet')).toBeInTheDocument());
    await rightsRead();
    expect(screen.getByRole('link', { name: 'Open shop' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Add service shop' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /new project/i })).not.toBeInTheDocument();
  });

  test('a Developer is offered to add a service', async () => {
    list(DEVELOPER);
    expect(await screen.findByRole('link', { name: 'Add service shop' })).toBeInTheDocument();
  });

  test('a Viewer with no project is not offered to create the first one', async () => {
    list({ ...VIEWER, projects: [] });
    await screen.findByText('No projects yet.');
    await rightsRead();
    expect(screen.queryByRole('link', { name: /create your first project/i })).not.toBeInTheDocument();
  });

  test('an Owner with no project is offered to create the first one', async () => {
    list({ projects: [] });
    expect(await screen.findByRole('link', { name: /create your first project/i })).toBeInTheDocument();
  });
});

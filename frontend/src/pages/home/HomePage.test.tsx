import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { render } from '@testing-library/react';
import { HomePage } from './HomePage';
import { RecentlyVisitedWidget } from './HomeWidgets';
import { recordVisit } from './recentlyVisited';
import { api } from '../../api/client';
import { mountWith, oneProjectEach, project } from '../../test/homeFixtures';

vi.mock('../../hooks/useProjectRole', async (original) => (await import('../../test/projectRole')).asOwner(original));

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const NOW = Date.now();
const iso = (days: number) => new Date(NOW + days * 86_400_000).toISOString();

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
});

describe('Home', () => {
  test('shows the header and every widget that has data behind it', async () => {
    mountWith({ projects: [project('p1', { projectName: 'Reading list' }), project('p2', { status: 'PAUSED' })] }, <HomePage />);
    expect(await screen.findByRole('heading', { name: 'Home' })).toBeInTheDocument();
    expect(await screen.findByText('Acme')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /new project/i })).toHaveAttribute('href', '/provision');
    for (const name of ['Recently visited', 'Health', 'Credits & usage', 'Security', 'Build something']) {
      expect(await screen.findByRole('region', { name })).toBeInTheDocument();
    }
    expect(screen.queryByRole('region', { name: 'Latest activity' })).not.toBeInTheDocument();
    const health = within(screen.getByRole('region', { name: 'Health' }));
    expect(health.getByText('Running').nextSibling).toHaveTextContent('1');
    expect(health.getByText('Paused').nextSibling).toHaveTextContent('1');
  });

  // EXC-1267: a project with no database and nothing running is not "Running".
  test('health counts a project with no database only when an app runs or a site is live in it', async () => {
    const bare = (id: string) => project(id, { noDatabase: true });
    mountWith({
      projects: [bare('empty'), bare('app'), bare('stopped'), bare('site')],
      apps: { app: [{ id: 'a1', name: 'web', status: 'ACTIVE' }], stopped: [{ id: 'a2', name: 'old', status: 'PAUSED' }] },
      sites: { site: [{ id: 's1', name: 'docs', liveDeployId: 'd1' }] },
    }, <HomePage />);
    const health = within(await screen.findByRole('region', { name: 'Health' }));
    await waitFor(() => expect(health.getByText('Running').nextSibling).toHaveTextContent('2'));
    expect(health.getByText('2 with no database')).toBeInTheDocument();
  });

  test('the attention bar shows a paused project with Resume and Delete, and hides when there is nothing', async () => {
    mountWith({ projects: [project('p2', { projectName: 'mcp-test', status: 'PAUSED', pauseReason: 'idle_7d', lastActiveAt: iso(-5) })] }, <HomePage />);
    const bar = await screen.findByRole('region', { name: 'Needs your attention' });
    expect(bar).toHaveTextContent('mcp-test');
    expect(within(bar).getByRole('button', { name: 'Resume mcp-test' })).toBeInTheDocument();
    expect(within(bar).getByRole('link', { name: 'Delete mcp-test' })).toHaveAttribute('href', '/project/p2/settings');
  });

  // EXC-1550
  test('a project scheduled for deletion is named with its date and the way back; brought back it is an ordinary one', async () => {
    const leaving = project('p1', { projectName: 'shop', status: 'PENDING_DELETION', deletionDueAt: iso(5) });
    const page = mountWith({ projects: [leaving] }, <HomePage />);
    const bar = await screen.findByRole('region', { name: 'Needs your attention' });
    expect(bar).toHaveTextContent(/shop is scheduled for deletion on .+ Until then an Owner can bring it back\./);
    expect(within(bar).getByRole('link', { name: 'Cancel deletion shop' })).toHaveAttribute('href', '/project/p1/settings');
    page.unmount();
    mountWith({ projects: [{ ...leaving, status: 'ACTIVE', deletionDueAt: undefined }] }, <HomePage />);
    const health = within(await screen.findByRole('region', { name: 'Health' }));
    expect(health.getByText('Running').nextSibling).toHaveTextContent('1');
    expect(screen.queryByRole('region', { name: 'Needs your attention' })).not.toBeInTheDocument();
  });

  test('a project whose removal has begun is nowhere on Home, with and without a failed step', async () => {
    recordVisit('/project/p1');
    recordVisit('/project/p2');
    mountWith({ projects: [
      project('p0', { projectName: 'blog' }), project('p1', { projectName: 'shop', status: 'DELETING' }),
      project('p2', { projectName: 'old-shop', status: 'DELETING', deletionError: 'the deletion did not complete' }),
    ] }, <HomePage />);
    const health = within(await screen.findByRole('region', { name: 'Health' }));
    expect(health.getByText('Running').nextSibling).toHaveTextContent('1');
    expect(screen.queryByText(/shop/)).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Needs your attention' })).not.toBeInTheDocument();
  });

  test('no attention bar when everything is fine', async () => {
    mountWith({ projects: [project('p1')], tokens: [{ id: 't', name: 'ok', expiresAt: iso(100), projectId: 'p1' }] }, <HomePage />);
    await screen.findByRole('region', { name: 'Health' });
    expect(screen.queryByRole('region', { name: 'Needs your attention' })).not.toBeInTheDocument();
  });

  test('keys appear in the attention bar and the security widget', async () => {
    mountWith({
      projects: [project('p1')],
      tokens: [{ id: 't1', name: 'old-ci', expiresAt: iso(-3) }, { id: 't2', name: 'soon', expiresAt: iso(30), projectId: 'p1' }],
    }, <HomePage />);
    const bar = await screen.findByRole('region', { name: 'Needs your attention' });
    expect(bar).toHaveTextContent('old-ci');
    expect(within(bar).getByRole('link', { name: 'Revoke old-ci' })).toHaveAttribute('href', '/account/tokens');
    const security = within(screen.getByRole('region', { name: 'Security' }));
    await waitFor(() => expect(security.getByText('Keys expiring in 60 days').nextSibling).toHaveTextContent('1'));
    expect(security.getByText('Keys with access to every project').nextSibling).toHaveTextContent('0');
  });

  test('counts databases open to the internet, and says when some could not be checked', async () => {
    mountWith({
      projects: [project('open'), project('closed'), project('port-off')],
      allowed: {
        open: { access: 'any', sources: [], publicEnabled: true },
        closed: { access: 'listed', sources: ['1.2.3.4/32'], publicEnabled: true },
        'port-off': { access: 'any', sources: [], publicEnabled: false },
      },
    }, <HomePage />);
    const security = within(await screen.findByRole('region', { name: 'Security' }));
    await waitFor(() => expect(security.getByText('Databases open to the internet').nextSibling).toHaveTextContent('1'));
  });

  test('when a database could not be checked the open count is not claimed', async () => {
    mountWith({
      projects: [project('open'), project('unreadable')],
      allowed: { open: { access: 'any', sources: [], publicEnabled: true } },
      failAllowed: ['unreadable'],
    }, <HomePage />);
    const security = within(await screen.findByRole('region', { name: 'Security' }));
    await waitFor(() => expect(security.getByText(/1 database could not be checked/)).toBeInTheDocument());
    expect(security.getByText('Databases open to the internet').nextSibling).toHaveTextContent('—');
  });

  test('credits & usage shows the plan and project use, no money figure, and links to usage', async () => {
    const free = { tier: 'FREE', version: 0, maxProjects: 2, maxApps: 2, storageSize: '5Gi', maxStorageSize: '5Gi', cpu: '0.5', memory: '512Mi' };
    mountWith({ projects: [project('p1'), project('p2')], containers: oneProjectEach([project('p1'), project('p2')]), tiers: [free] }, <HomePage />);
    const credits = within(await screen.findByRole('region', { name: 'Credits & usage' }));
    expect(await credits.findByText('Projects')).toBeInTheDocument();
    expect(credits.getByText('Plan').nextSibling).toHaveTextContent('Free');
    await waitFor(() => expect(credits.getByText('Projects').nextSibling).toHaveTextContent('2 of 2'));
    expect(credits.getByRole('link', { name: /usage details/i })).toHaveAttribute('href', '/usage');
    expect(credits.queryByText(/\$|soon|yet/i)).not.toBeInTheDocument();
  });

  test('recently visited lists what this browser opened, newest first, without deleted projects', async () => {
    recordVisit('/account/tokens');
    recordVisit('/project/gone');
    recordVisit('/project/p1/database/tables');
    mountWith({ projects: [project('p1', { projectName: 'Reading list' })] }, <HomePage />);
    const recent = within(await screen.findByRole('region', { name: 'Recently visited' }));
    await waitFor(() => expect(recent.getAllByRole('listitem')).toHaveLength(2));
    const items = recent.getAllByRole('listitem');
    expect(items[0]).toHaveTextContent('Reading list › Tables');
    expect(items[1]).toHaveTextContent('Access keys');
    expect(recent.queryByText(/gone/)).not.toBeInTheDocument();
  });

  test('build links open the create flows', async () => {
    mountWith({ projects: [project('p1')] }, <HomePage />);
    const build = within(await screen.findByRole('region', { name: 'Build something' }));
    expect(build.getByRole('link', { name: /Create a Postgres database/ })).toHaveAttribute('href', '/provision');
    await waitFor(() => expect(build.getByRole('link', { name: /container image/ })).toHaveAttribute('href', '/project/p1/containers/new'));
    expect(build.getByRole('link', { name: /static site/ })).toHaveAttribute('href', '/project/p1/sites/new');
    expect(build.getByRole('link', { name: /AI coding tool/ })).toHaveAttribute('href', '/project/p1/ai-tools');
  });

  test('widgets can be hidden and the choice is remembered', async () => {
    mountWith({ projects: [project('p1')] }, <HomePage />);
    await screen.findByRole('region', { name: 'Security' });
    await userEvent.click(screen.getByRole('button', { name: /customize widgets/i }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Security' }));
    expect(screen.queryByRole('region', { name: 'Security' })).not.toBeInTheDocument();
    expect(JSON.parse(localStorage.getItem('studio.home.hiddenWidgets') ?? '[]')).toEqual(['security']);
  });

  test('a failed project load says so instead of showing zeros', async () => {
    mountWith({ projects: [], failProjects: true }, <HomePage />);
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not load your projects/i);
    expect(screen.queryByRole('region', { name: 'Health' })).not.toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent(/security/i);
    expect(screen.queryByText(/create a project first/i)).not.toBeInTheDocument();
    const security = within(screen.getByRole('region', { name: 'Security' }));
    expect(security.getByText('Databases open to the internet').nextSibling).toHaveTextContent('—');
  });

  test('while projects load there is no "create a project first" hint, no health figures and no security guess', async () => {
    mountWith({ projects: [], hangProjects: true }, <HomePage />);
    const build = within(await screen.findByRole('region', { name: 'Build something' }));
    expect(build.getByRole('link', { name: /Create a Postgres database/ })).toBeInTheDocument();
    expect(screen.queryByText(/create a project first/i)).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Health' })).not.toBeInTheDocument();
    const security = within(screen.getByRole('region', { name: 'Security' }));
    expect((await security.findByText('Databases open to the internet')).nextSibling).toHaveTextContent('—');
  });

  test('visits remembered in this browser are not shown while the projects are still loading', async () => {
    localStorage.setItem('studio.recentlyVisited.u1', JSON.stringify(['/account/tokens']));
    mountWith({ projects: [], hangProjects: true }, <HomePage />);
    await screen.findByRole('region', { name: 'Build something' });
    expect(screen.queryByRole('region', { name: 'Recently visited' })).not.toBeInTheDocument();
    expect(screen.queryByText('Access keys')).not.toBeInTheDocument();
  });

  test('with no projects at all the hint is shown once loading is over', async () => {
    mountWith({ projects: [] }, <HomePage />);
    expect(await screen.findByText(/create a project first/i)).toBeInTheDocument();
  });

  test('a project of an organization the person is not in is ignored', async () => {
    mountWith({ projects: [project('p1'), project('foreign', { orgId: 'org-other', status: 'PAUSED' })] }, <HomePage />);
    const health = within(await screen.findByRole('region', { name: 'Health' }));
    expect(health.getByText('Running').nextSibling).toHaveTextContent('1');
    expect(health.getByText('Paused').nextSibling).toHaveTextContent('0');
    expect(screen.queryByRole('region', { name: 'Needs your attention' })).not.toBeInTheDocument();
  });

  test('Resume announces that it is working', async () => {
    mountWith({ projects: [project('p2', { projectName: 'mcp-test', status: 'PAUSED' })] }, <HomePage />);
    vi.mocked(api.post).mockImplementation((() => new Promise(() => {})) as never);
    await userEvent.click(await screen.findByRole('button', { name: 'Resume mcp-test' }));
    expect(await screen.findByRole('status')).toHaveTextContent(/resuming mcp-test/i);
  });

  test('a limited account is asked to verify on Home, a verified one is not', async () => {
    const status = (state: string) => ({ state, emailVerified: true, githubConfigured: true, policy: { minAgeDays: 90, minPublicEvents: 5, activityWindowDays: 90, minRepos: 3, repoMinAgeDays: 30 } });
    for (const [state, shown] of [['limited', true], ['full', false]] as const) {
      mountWith({ projects: [project('p1')], features: { limitedtrial: true } }, <HomePage />);
      const base = vi.mocked(api.get).getMockImplementation()!;
      vi.mocked(api.get).mockImplementation(((url: string) => (url === '/trust/' ? Promise.resolve({ data: status(state) }) : base(url))) as never);
      await screen.findByRole('region', { name: 'Health' });
      if (shown) {
        expect(await screen.findByRole('region', { name: 'Verify your account' })).toBeInTheDocument();
      } else {
        await waitFor(() => expect(api.get).toHaveBeenCalledWith('/trust/'));
        expect(screen.queryByRole('region', { name: 'Verify your account' })).not.toBeInTheDocument();
      }
      document.body.innerHTML = '';
    }
  });
});

describe('Recently visited widget, MySQL', () => {
  test('marks an app page Alpha beside its title, not beside the engine', () => {
    render(<MemoryRouter><RecentlyVisitedWidget visits={[{ to: '/a', title: 'shop › Containers', kind: 'Postgres', mark: 'alpha' }]} /></MemoryRouter>);
    expect(screen.getByRole('link', { name: /shop/ })).toHaveTextContent(/^shop › Containers AlphaPostgres$/);
  });

  test('marks a MySQL page Alpha and leaves the others alone', () => {
    render(<MemoryRouter><RecentlyVisitedWidget visits={[{ to: '/a', title: 'shop › Tables', kind: 'MySQL' }, { to: '/b', title: 'desk › Tables', kind: 'Postgres' }]} /></MemoryRouter>);
    expect(screen.getByRole('link', { name: /shop/ })).toHaveTextContent('MySQL Alpha');
    expect(screen.getByRole('link', { name: /desk/ })).not.toHaveTextContent(/Alpha|Beta/);
  });
});

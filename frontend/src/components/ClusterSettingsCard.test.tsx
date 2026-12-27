import { describe, test, expect, beforeEach, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ClusterSettingsCard } from './ClusterSettingsCard';
import { api } from '../api/client';
import type { DatabaseInstance } from '../types';
import type { ClusterSettings } from '../api/clusterSettings';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const settings: ClusterSettings = {
  projectId: 'p-1',
  tier: 'FREE',
  orgTier: 'FREE',
  storageSize: '2Gi',
  storageStart: '5Gi',
  storageLimit: '5Gi',
  storageUsedBytes: 1073741824,
  canChange: true,
  instances: 1,
  maxCopies: 0,
  growRestartsPrimary: false,
  planChangeRestarts: false,
  readLoginOffered: false,
  serverless: false,
  serverlessOffered: false,
  cpu: '0.5',
  memory: '512Mi',
  parameters: { work_mem: '4MB' },
  tunableParameters: ['jit', 'work_mem'],
};

function project(overrides: Partial<DatabaseInstance> = {}): DatabaseInstance {
  return { projectId: 'p-1', status: 'ACTIVE', ...overrides } as DatabaseInstance;
}

function renderCard(instance: DatabaseInstance, current = settings) {
  vi.mocked(api.get).mockResolvedValue({ data: current } as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ClusterSettingsCard project={instance} />
    </QueryClientProvider>,
  );
}

describe('ClusterSettingsCard', () => {
  beforeEach(() => vi.clearAllMocks());

  // Disk, plan and Postgres settings are changed on Kubernetes only; a single host refuses the read with a 400.
  test('a single-host project shows no card and never asks the cluster', async () => {
    const mounted = renderCard(project({ deploymentMode: 'docker' }));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(mounted.queryByTestId('cluster-settings-card')).toBeNull();
    expect(api.get).not.toHaveBeenCalled();
  });

  // The control of the test above: the same card of a cluster project reads its settings.
  test('a cluster project reads its settings', async () => {
    renderCard(project({ deploymentMode: 'k8s' }));
    await screen.findByTestId('cluster-settings-card');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision/p-1/cluster'));
  });

  // EXC-1260: a MySQL database grows its disk here; the settings are Postgres controls.
  test('a MySQL project is offered the disk and nothing about Postgres', async () => {
    renderCard(project({ databaseType: 'MYSQL' }), {
      ...settings, maxCopies: 3, parameters: {}, tunableParameters: [],
    });
    const card = await screen.findByTestId('cluster-settings-card');
    expect(await screen.findByTestId('resize-input')).toBeInTheDocument();
    expect(card).toHaveTextContent('disk 2Gi');
    expect(card).toHaveTextContent('grows up to 5Gi on this plan');
    expect(card).not.toHaveTextContent('Postgres');
    // Copies are grown over the API or MCP, which ask for the yes to the write pause.
    expect(screen.queryByTestId('copies-card')).not.toBeInTheDocument();
  });

  test('a MySQL disk is grown after confirmation', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...settings, storageSize: '4Gi' } } as never);
    renderCard(project({ databaseType: 'MYSQL' }), { ...settings, parameters: {}, tunableParameters: [] });
    await userEvent.type(await screen.findByTestId('resize-input'), '4');
    await userEvent.click(screen.getByTestId('resize-btn'));
    await userEvent.click(await screen.findByRole('button', { name: 'Grow' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p-1/storage', { size: '4Gi' }));
    await waitFor(() => expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('disk 4Gi'));
  });

  // The Free plan's disk is fixed: the server would refuse any change.
  test('a MySQL project at its plan disk is offered no growth', async () => {
    renderCard(project({ databaseType: 'MYSQL' }), {
      ...settings, storageSize: '5Gi', parameters: {}, tunableParameters: [],
    });
    const card = await screen.findByTestId('cluster-settings-card');
    await waitFor(() => expect(card).toHaveTextContent('fixed at 5Gi on this plan'));
    expect(screen.queryByTestId('resize-input')).not.toBeInTheDocument();
  });

  // EXC-1012: the server refuses a bigger disk until the new copies are full.
  test('a MySQL project whose copies fill is told to wait and offered no growth', async () => {
    renderCard(project({ databaseType: 'MYSQL' }), {
      ...settings, copiesFilling: true, parameters: {}, tunableParameters: [],
    });
    const card = await screen.findByTestId('cluster-settings-card');
    await waitFor(() => expect(card).toHaveTextContent('The disk can grow once the new copies are full.'));
    expect(card).toHaveTextContent('Until then you can free room by dropping or emptying tables you do not need, or contact support.');
    expect(screen.queryByTestId('resize-input')).not.toBeInTheDocument();
  });

  // EXC-1244: a MySQL database moves onto its organization's plan here, in words that are true of it.
  const onFree: ClusterSettings = {
    ...settings, orgTier: 'STANDARD', planChangeRestarts: true, maxCopies: 3, parameters: {}, tunableParameters: [],
  };

  async function openMySQLMove(current: ClusterSettings) {
    renderCard(project({ databaseType: 'MYSQL' }), current);
    await userEvent.click(await screen.findByTestId('tier-apply-btn'));
    return screen.findByRole('dialog');
  }

  test('a MySQL server that restarts for the move says so and is offered no later time', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...onFree, tier: 'STANDARD' } } as never);
    const dialog = await openMySQLMove(onFree);
    expect(dialog).toHaveTextContent('Its one server restarts');
    expect(dialog).toHaveTextContent('reading and writing stop, usually for about a minute');
    expect(dialog).toHaveTextContent('counts against your organization\'s plan and credit');
    expect(dialog).not.toHaveTextContent('Pick a time');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Restart now' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', { tier: 'STANDARD', acceptRestart: true }));
    await waitFor(() => expect(screen.queryByTestId('tier-apply-btn')).not.toBeInTheDocument());
    expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('Plan: STANDARD');
  });

  test('a MySQL move that changes nothing on the server says it keeps running', async () => {
    const dialog = await openMySQLMove({ ...onFree, planChangeRestarts: false });
    expect(dialog).toHaveTextContent('keeps running');
    expect(dialog).not.toHaveTextContent('restarts');
  });

  test('a MySQL database with three copies says they restart in turn and writing pauses', async () => {
    const dialog = await openMySQLMove({ ...onFree, instances: 3, planChangeRestarts: false });
    expect(dialog).toHaveTextContent('one at a time');
    expect(dialog).toHaveTextContent('Writing pauses briefly');
  });

  test('a MySQL project on its organization plan is offered no move', async () => {
    renderCard(project({ databaseType: 'MYSQL' }), { ...onFree, orgTier: 'FREE' });
    expect(await screen.findByTestId('cluster-settings-card')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('Plan: FREE'));
    expect(screen.queryByTestId('tier-apply-btn')).not.toBeInTheDocument();
  });

  test('a MySQL project whose copies fill is offered no move yet', async () => {
    renderCard(project({ databaseType: 'MYSQL' }), { ...onFree, copiesFilling: true });
    const card = await screen.findByTestId('cluster-settings-card');
    await waitFor(() => expect(card).toHaveTextContent('The plan can change once the new copies are full.'));
    expect(screen.queryByTestId('tier-apply-btn')).not.toBeInTheDocument();
  });

  // The control of the test above: the same answer offers a Postgres project both.
  test('a Postgres project is offered the disk and the copies', async () => {
    renderCard(project({ databaseType: 'POSTGRESQL' }), { ...settings, maxCopies: 3 });
    expect(await screen.findByTestId('resize-btn')).toBeInTheDocument();
    expect(screen.getByTestId('copies-card')).toBeInTheDocument();
  });

  test('shows the disk against the plan and the size the cluster runs', async () => {
    renderCard(project());
    const card = await screen.findByTestId('cluster-settings-card');
    await waitFor(() => expect(card).toHaveTextContent('1.00 GB used'));
    expect(card).toHaveTextContent('disk 2Gi');
    expect(card).toHaveTextContent('grows up to 5Gi');
    expect(card).toHaveTextContent('1 instance');
    expect(card).toHaveTextContent('512Mi');
  });

  test('grows the disk only after confirmation, then shows the answered size', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({
      data: { ...settings, storageSize: '4Gi' },
    } as never);
    renderCard(project());

    await user.type(await screen.findByTestId('resize-input'), '4');
    await user.click(screen.getByTestId('resize-btn'));
    expect(api.post).not.toHaveBeenCalled();
    await user.click(await screen.findByTestId('modal-confirm'));

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/provision/p-1/storage', { size: '4Gi' }),
    );
    await waitFor(() =>
      expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('disk 4Gi'),
    );
  });

  test('never offers a size at or below the current disk', async () => {
    const user = userEvent.setup();
    renderCard(project());
    await user.type(await screen.findByTestId('resize-input'), '2');
    expect(screen.getByTestId('resize-btn')).toBeDisabled();
  });

  test('shows the control plane reason when a change is refused', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockRejectedValueOnce({
      response: { data: { error: 'postgres parameter not allowed: work_mem' } },
    });
    renderCard(project());

    const row = await screen.findByTestId('param-work_mem');
    await user.clear(within(row).getByRole('textbox'));
    await user.type(within(row).getByRole('textbox'), '1GB');
    await user.click(screen.getByTestId('params-save-btn'));

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/provision/p-1/parameters', {
        parameters: { work_mem: '1GB' },
      }),
    );
    expect(await screen.findByTestId('cluster-settings-error')).toHaveTextContent(
      'postgres parameter not allowed',
    );
  });

  // EXC-555: the second of two saves answered "project is busy", hiding the
  // first one's real reason.
  test('a double-clicked save sends one request', async () => {
    let finish: (value: unknown) => void = () => {};
    vi.mocked(api.put).mockImplementation(() => new Promise((resolve) => { finish = resolve; }) as never);
    renderCard(project());
    const saveButton = await screen.findByTestId('params-save-btn');
    fireEvent.click(saveButton);
    fireEvent.click(saveButton);
    finish({ data: settings });
    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1));
  });

  test('sends only the settings that have a value', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockResolvedValueOnce({
      data: { ...settings, parameters: { jit: 'off' } },
    } as never);
    renderCard(project());

    await user.clear(within(await screen.findByTestId('param-work_mem')).getByRole('textbox'));
    await user.type(within(screen.getByTestId('param-jit')).getByRole('textbox'), 'off');
    await user.click(screen.getByTestId('params-save-btn'));

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/provision/p-1/parameters', {
        parameters: { jit: 'off' },
      }),
    );
  });

  test('values are sent trimmed', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockResolvedValueOnce({ data: settings } as never);
    renderCard(project());

    const workMem = within(await screen.findByTestId('param-work_mem')).getByRole('textbox');
    await user.clear(workMem);
    await user.type(workMem, '  64 MB ');
    await user.type(within(screen.getByTestId('param-jit')).getByRole('textbox'), ' OFF');
    await user.click(screen.getByTestId('params-save-btn'));

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/provision/p-1/parameters', {
        parameters: { work_mem: '64 MB', jit: 'OFF' },
      }),
    );
  });

  test('each setting shows an example value and the units it takes', async () => {
    renderCard(project());
    expect(
      within(await screen.findByTestId('param-work_mem')).getByRole('textbox'),
    ).toHaveAttribute('placeholder', '4MB');
    expect(within(screen.getByTestId('param-jit')).getByRole('textbox')).toHaveAttribute(
      'placeholder',
      'off',
    );
    expect(screen.getByText(/Memory takes kB, MB, GB or TB/)).toBeInTheDocument();
  });

  // The tier follows the organization; the card can only apply the org's plan.
  test('offers to move onto the organization plan when it differs', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({
      data: { ...settings, tier: 'STANDARD', orgTier: 'STANDARD' },
    } as never);
    renderCard(project(), { ...settings, orgTier: 'STANDARD' });

    await user.click(await screen.findByTestId('tier-apply-btn'));
    await user.click(await screen.findByTestId('modal-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', { tier: 'STANDARD' }),
    );
  });

  test('has nothing to apply when the project is on the organization plan', async () => {
    renderCard(project());
    expect(await screen.findByTestId('tier-apply-btn')).toBeDisabled();
  });

  test('is closed on a project that is not active', async () => {
    renderCard(project({ status: 'PROVISIONING' }));
    expect(await screen.findByTestId('cluster-settings-inactive')).toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalled();
  });

  // EXC-1305: a planned move still runs after a resume, so a paused project shows it and lets it be cancelled.
  const planned = { tier: 'STANDARD', at: '2026-10-05T03:00:00Z', missed: false };

  test('a paused project shows its planned move and cancels it', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ data: settings } as never);
    renderCard(project({ status: 'PAUSED' }), { ...settings, orgTier: 'STANDARD', scheduledPlanChange: planned });

    expect(await screen.findByTestId('planned-change')).toHaveTextContent('The database moves onto STANDARD on');
    // Nothing else can change while paused.
    expect(screen.getByTestId('cluster-settings-inactive')).toBeInTheDocument();
    expect(screen.queryByTestId('tier-apply-btn')).not.toBeInTheDocument();
    expect(screen.queryByTestId('params-save-btn')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Cancel the planned move' }));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', { tier: 'STANDARD', cancelScheduled: true }),
    );
    await waitFor(() => expect(screen.queryByTestId('planned-change')).not.toBeInTheDocument());
  });

  test('a paused project with a missed move does not offer to move now', async () => {
    renderCard(project({ status: 'PAUSED' }), { ...settings, scheduledPlanChange: { ...planned, missed: true } });
    const note = await screen.findByTestId('planned-change');
    expect(note).toHaveTextContent('was not made. Choose a new time or move when the project is active.');
    expect(screen.getByRole('button', { name: 'Dismiss the missed move' })).toBeInTheDocument();
  });

  test('a paused project shows why a cancel was refused', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce(new Error('cancel refused'));
    renderCard(project({ status: 'PAUSED' }), { ...settings, scheduledPlanChange: planned });
    await user.click(await screen.findByRole('button', { name: 'Cancel the planned move' }));
    expect(await screen.findByText('cancel refused')).toBeInTheDocument();
    expect(screen.getByTestId('planned-change')).toBeInTheDocument();
  });
});

describe('ClusterSettingsCard states', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows why the settings could not be read', async () => {
    vi.mocked(api.get).mockRejectedValueOnce(new Error('network down'));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ClusterSettingsCard project={project()} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText('network down')).toBeInTheDocument();
  });

  test('never offers a disk above the plan', async () => {
    const user = userEvent.setup();
    renderCard(project());
    await user.type(await screen.findByTestId('resize-input'), '6');
    expect(screen.getByTestId('resize-btn')).toBeDisabled();
  });

  test('shows the reason a plan change was refused', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce({
      response: { data: { error: 'the platform has no room for the plan' } },
    });
    renderCard(project(), { ...settings, orgTier: 'STANDARD' });
    await user.click(await screen.findByTestId('tier-apply-btn'));
    await user.click(await screen.findByTestId('modal-confirm'));
    expect(await screen.findByTestId('cluster-settings-error')).toHaveTextContent('no room');
  });
});

describe('ClusterSettingsCard limits and roles', () => {
  beforeEach(() => vi.clearAllMocks());

  // Enterprise grows to 2Ti: the ceiling is read in TiB as well as GiB.
  test('offers growth up to a maximum given in TiB', async () => {
    const user = userEvent.setup();
    renderCard(project(), {
      ...settings,
      storageSize: '500Gi',
      storageStart: '500Gi',
      storageLimit: '2Ti',
    });
    await user.type(await screen.findByTestId('resize-input'), '2048');
    expect(screen.getByTestId('resize-btn')).toBeEnabled();
    await user.clear(screen.getByTestId('resize-input'));
    await user.type(screen.getByTestId('resize-input'), '2049');
    expect(screen.getByTestId('resize-btn')).toBeDisabled();
  });

  test('says a disk that cannot grow is fixed', async () => {
    renderCard(project(), { ...settings, storageSize: '5Gi' });
    await waitFor(() =>
      expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('fixed'),
    );
  });

  test('says when the space used could not be read', async () => {
    renderCard(project(), { ...settings, storageUsedBytes: null });
    await waitFor(() =>
      expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('used: unknown'),
    );
  });

  // Changing size, plan or settings is for admins; others only read.
  test('hides every change from a caller who may not make it', async () => {
    renderCard(project(), { ...settings, canChange: false, orgTier: 'STANDARD' });
    await waitFor(() =>
      expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('disk 2Gi'),
    );
    expect(screen.queryByTestId('resize-btn')).not.toBeInTheDocument();
    expect(screen.queryByTestId('tier-apply-btn')).not.toBeInTheDocument();
    expect(screen.queryByTestId('params-save-btn')).not.toBeInTheDocument();
    expect(screen.getByTestId('param-work_mem')).toHaveTextContent('4MB');
  });
});

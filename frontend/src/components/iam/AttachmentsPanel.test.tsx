import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AttachmentsPanel } from './AttachmentsPanel';
import type { Attachment, Policy } from '../../api/iam';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

const PROJECTS = [
  { id: 'prj-abc', orgId: 'o1', name: 'shop', status: 'ACTIVE', createdAt: '', services: [] },
  { id: 'prj-other', orgId: 'o2', name: 'elsewhere', status: 'ACTIVE', createdAt: '', services: [] },
];

const policies = [
  { id: 'Viewer', name: 'Viewer', managed: true },
  { id: 'pol-1', name: 'deployers', managed: false },
] as Policy[];
// The scope grammar the server enforces (normaliseScope in server-go/internal/handler/iam_resources.go): "*", or
// "project/" and one project id. A bare id is a 400.
const serverTakesScope = (scope: string) => scope === '*' || /^project\/[^/]+$/.test(scope);
const held: Attachment[] = [{ policy: 'Viewer', managed: true, scope: '*', denyBearing: false }];

function setup(overrides: Partial<Parameters<typeof AttachmentsPanel>[0]> = {}) {
  const load = vi.fn().mockResolvedValue(held);
  const attach = vi.fn().mockResolvedValue(undefined);
  const detach = vi.fn().mockResolvedValue(undefined);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <AttachmentsPanel orgId="o1" queryKey={['held', 'u1']} policies={policies} load={load} attach={attach} detach={detach} {...overrides} />
    </QueryClientProvider>,
  );
  return { load, attach, detach };
}

describe('AttachmentsPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockResolvedValue({ data: PROJECTS } as never);
  });

  test('lists what is held, naming a custom policy by its name', async () => {
    setup({ load: vi.fn().mockResolvedValue([...held, { policy: 'pol-1', managed: false, scope: 'prj-abc', denyBearing: true }]) });
    const rows = await screen.findAllByTestId('held-row');
    expect(rows).toHaveLength(2);
    expect(within(rows[1]).getByText('deployers')).toBeInTheDocument();
    expect(within(rows[1]).getByText('prj-abc')).toBeInTheDocument();
    expect(within(rows[0]).getByText('Whole organization')).toBeInTheDocument();
    expect(within(rows[1]).getByText('deny')).toBeInTheDocument();
  });

  test('attaches a policy across the org', async () => {
    const u = userEvent.setup();
    const { attach, load } = setup();
    await screen.findByTestId('held-row');
    await u.selectOptions(screen.getByLabelText('Policy'), 'pol-1');
    await u.click(screen.getByRole('button', { name: 'Attach' }));
    await waitFor(() => expect(attach).toHaveBeenCalledWith({ policy: 'pol-1', scope: '*' }, expect.anything()));
    await waitFor(() => expect(load).toHaveBeenCalledTimes(2));
  });

  test('a project of this organization is picked by name', async () => {
    const u = userEvent.setup();
    const { attach } = setup();
    await screen.findByTestId('held-row');
    await u.selectOptions(screen.getByLabelText('Scope'), 'project');
    await screen.findByRole('option', { name: 'shop' });
    expect(screen.queryByRole('option', { name: 'elsewhere' })).not.toBeInTheDocument();
    await u.selectOptions(screen.getByLabelText('Project'), 'shop');
    await u.click(screen.getByRole('button', { name: 'Attach' }));
    await waitFor(() => expect(attach).toHaveBeenCalledWith({ policy: 'Viewer', scope: 'project/prj-abc' }, expect.anything()));
    expect(serverTakesScope(attach.mock.calls[0][0].scope)).toBe(true);
  });

  test('a project scope with no project picked is not sent', async () => {
    const u = userEvent.setup();
    const { attach } = setup();
    await screen.findByTestId('held-row');
    await u.selectOptions(screen.getByLabelText('Scope'), 'project');
    await screen.findByRole('option', { name: 'shop' });
    expect(screen.getByRole('button', { name: 'Attach' })).toBeDisabled();
    expect(attach).not.toHaveBeenCalled();
  });

  test('a project list that cannot be read says so', async () => {
    const u = userEvent.setup();
    vi.mocked(api.get).mockRejectedValue({ response: { status: 500, data: { error: 'projects unavailable' } } });
    setup();
    await screen.findByTestId('held-row');
    await u.selectOptions(screen.getByLabelText('Scope'), 'project');
    expect(await screen.findByRole('alert')).toHaveTextContent('projects unavailable');
  });

  test('detaches at the held scope', async () => {
    const u = userEvent.setup();
    const { detach } = setup();
    const row = await screen.findByTestId('held-row');
    await u.click(within(row).getByRole('button', { name: /detach/i }));
    await waitFor(() => expect(detach).toHaveBeenCalledWith({ policy: 'Viewer', scope: '*' }, expect.anything()));
  });

  test('shows the server refusal text as it is', async () => {
    const u = userEvent.setup();
    const attach = vi.fn().mockRejectedValue({ response: { status: 403, data: { error: 'that gives more than you hold' } } });
    setup({ attach });
    await screen.findByTestId('held-row');
    await u.click(screen.getByRole('button', { name: 'Attach' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('that gives more than you hold');
  });

  test('shows the detach refusal as well', async () => {
    const u = userEvent.setup();
    const detach = vi.fn().mockRejectedValue({ response: { status: 403, data: { error: 'you cannot lift your own deny' } } });
    setup({ detach });
    const row = await screen.findByTestId('held-row');
    await u.click(within(row).getByRole('button', { name: /detach/i }));
    expect(await screen.findByRole('alert')).toHaveTextContent('you cannot lift your own deny');
  });

  test('says so when nothing is held, and when the list cannot load', async () => {
    setup({ load: vi.fn().mockResolvedValue([]) });
    expect(await screen.findByText('Holds no policy.')).toBeInTheDocument();
  });

  test('a failed load shows the server text', async () => {
    setup({ load: vi.fn().mockRejectedValue({ response: { status: 500, data: { error: 'store down' } } }) });
    expect(await screen.findByRole('alert')).toHaveTextContent('store down');
  });
});

import { describe, test, expect, beforeEach, vi } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../api/client';
import { DbOverviewTab } from './DbOverviewTab';
import { database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// EXC-762: a failed database can be built again from its Overview, for an admin,
// behind studio_v2 and failedretry.

const failed = (extra = {}) => database({ currentStage: 'FAILED', status: 'FAILED', failureKind: 'timeout', ...extra });

async function show(project = failed()) {
  plane.features = { studio_v2: true, failedretry: true };
  plane.routes['/provision/p1'] = project;
  renderTab(<DbOverviewTab project={project} />);
  // Positive element first: an absence read before the flags and the role load proves nothing.
  expect(await screen.findByText('Live state')).toBeInTheDocument();
  await settle();
}

const tryAgain = () => screen.queryByRole('button', { name: /try again/i });

describe('retrying a failed database', () => {
  beforeEach(resetPlane);

  test('an admin sees Try again on a failed database when both flags are on', async () => {
    await show();
    expect(tryAgain()).toBeEnabled();
  });

  test.each([
    ['failedretry is off', { studio_v2: true, failedretry: false }, 'owner'],
    ['studio_v2 is off', { studio_v2: false, failedretry: true }, 'owner'],
    ['the caller is a developer', { studio_v2: true, failedretry: true }, 'developer'],
    ['the caller is a viewer', { studio_v2: true, failedretry: true }, 'viewer'],
  ])('there is no button when %s', async (_name, features, role) => {
    plane.role = role;
    plane.features = features;
    plane.routes['/provision/p1'] = failed();
    renderTab(<DbOverviewTab project={failed()} />);
    expect(await screen.findByText('Live state')).toBeInTheDocument();
    await settle();
    expect(tryAgain()).toBeNull();
  });

  test('a database that is not failed has no button', async () => {
    await show(database());
    expect(tryAgain()).toBeNull();
  });

  test('a project that already runs without a database is pointed to adding one, not to another retry', async () => {
    await show(database({ status: 'ACTIVE', currentStage: 'COMPLETED', noDatabase: true, failureKind: 'timeout' }));
    expect(tryAgain()).toBeNull();
  });

  test('a project that failed to be created without a database has nothing to build', async () => {
    await show(failed({ noDatabase: true }));
    expect(tryAgain()).toBeNull();
  });

  test('the button is disabled while a build runs', async () => {
    await show(failed({ status: 'PROVISIONING', currentStage: 'FAILED' }));
    expect(tryAgain()).toBeDisabled();
  });

  test('nothing is sent until the person confirms, and the dialog says what changes', async () => {
    await show();
    await userEvent.click(tryAgain()!);
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent(/new database name and user, so your connection string changes/i);
    expect(dialog).toHaveTextContent(/pooler and parameter-group settings go back to the plan defaults/i);
    expect(dialog).toHaveTextContent(/maintenance window and network settings are kept/i);
    expect(dialog).not.toHaveTextContent(/new owner password/i);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('the one-time password sentence is there only while one-time credentials are on', async () => {
    plane.features = { studio_v2: true, failedretry: true, onetimecredentials: true };
    plane.routes['/provision/p1'] = failed();
    renderTab(<DbOverviewTab project={failed()} />);
    await userEvent.click(await screen.findByRole('button', { name: /try again/i }));
    expect(await screen.findByRole('dialog')).toHaveTextContent(/new owner password, shown once/i);
  });

  test('confirming asks the server not to wait, then shows the new password once', async () => {
    plane.features = { studio_v2: true, failedretry: true, onetimecredentials: true };
    plane.routes['/provision/p1'] = failed();
    vi.mocked(api.post).mockResolvedValue({ status: 202, data: { projectId: 'p1', status: 'PROVISIONING', password: 'new-secret-1234' } } as never);
    renderTab(<DbOverviewTab project={failed()} />);
    await userEvent.click(await screen.findByRole('button', { name: /try again/i }));
    await userEvent.click(await screen.findByRole('button', { name: /yes, build it again/i }));

    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/retry', undefined, { headers: { Prefer: 'respond-async' } }));
    expect(await screen.findByText('new-secret-1234')).toBeInTheDocument();
    expect(screen.getByText(/shown once/i)).toBeInTheDocument();
  });

  test.each([
    [409, 'the cleanup of the failed attempt is still finishing; try again in a few minutes'],
    [429, 'too many retries; try again after 2026-12-02T11:00:00Z'],
  ])('a %i refusal is shown in the server\'s plain words', async (status, error) => {
    await show();
    vi.mocked(api.post).mockRejectedValue(Object.assign(new Error('x'), { response: { status, data: { error } } }));
    await userEvent.click(tryAgain()!);
    await userEvent.click(await screen.findByRole('button', { name: /yes, build it again/i }));
    expect(await screen.findByRole('alert')).toHaveTextContent(error);
  });
});

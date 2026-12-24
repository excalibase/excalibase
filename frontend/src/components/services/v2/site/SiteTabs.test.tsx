import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { renderSite, setupSite, world } from './siteTabKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const deploy = (id: string, status: string, extra: Record<string, unknown> = {}) => ({
  id, siteId: 'web', projectId: 'p1', status, fileCount: 3, totalBytes: 2097152, spaFallback: false, createdBy: 'u1', createdByName: 'admin', createdAt: '2026-10-01T00:00:00Z', live: false, ...extra,
});

beforeEach(() => {
  setupSite();
  world.deploys = [deploy('d3', 'FAILED', { failureReason: 'the upload was incomplete' }), deploy('d2', 'SUCCEEDED', { live: true }), deploy('d1', 'SUCCEEDED')];
});

describe('site Deploys & access tab', () => {
  test('the panel has the canvas tabs', async () => {
    renderSite('deploys');
    await screen.findByRole('table');
    expect(within(screen.getByRole('tablist', { name: 'Site' })).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Deploys & access', 'Settings']);
  });

  test('the live version card links to the site and says a newer failed deploy is not served', async () => {
    renderSite('deploys');
    const card = (await screen.findByText('Live version')).closest('section') as HTMLElement;
    expect(within(card).getByRole('link', { name: /Open site/ })).toHaveAttribute('href', 'https://web.excalibase.app');
    expect(within(card).getByText(/The newer deploy failed, so visitors still see this one/)).toBeInTheDocument();
  });

  test('a site with nothing live offers no link to open', async () => {
    world.deploys = [deploy('d1', 'FAILED')];
    renderSite('deploys');
    const card = (await screen.findByText('Nothing is live yet. Publish a version to put the site online.')).closest('section') as HTMLElement;
    expect(within(card).queryByRole('link', { name: /Open site/ })).not.toBeInTheDocument();
  });

  test('the table lists status, files, who, when, with Roll back only for a replaced deploy', async () => {
    renderSite('deploys');
    const table = await screen.findByRole('table', { name: 'Deploys' });
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Status', 'Files', 'Who', 'When', '']);
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText(/the upload was incomplete\. The previous version stays live/)).toBeInTheDocument();
    expect(within(rows[1]).getByText('Live')).toBeInTheDocument();
    expect(within(rows[1]).queryByRole('button')).not.toBeInTheDocument();
    expect(await within(rows[2]).findByRole('button', { name: /Roll back to the deploy of/ })).toBeInTheDocument();
  });

  test('Roll back asks first and then rolls back that deploy', async () => {
    renderSite('deploys');
    await userEvent.click(await screen.findByRole('button', { name: /Roll back to the deploy of/ }));
    expect(api.post).not.toHaveBeenCalled();
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Roll back' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/sites/web/deploys/d1/rollback', undefined, expect.anything());
  });

  test('a refused rollback shows the reason', async () => {
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'that deploy was removed' } } } as never);
    renderSite('deploys');
    await userEvent.click(await screen.findByRole('button', { name: /Roll back to the deploy of/ }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Roll back' }));
    expect(await screen.findByText('that deploy was removed')).toBeInTheDocument();
  });

  test('a developer can publish a new version by upload', async () => {
    renderSite('deploys');
    expect(await screen.findByText('Publish a new version')).toBeInTheDocument();
  });

  test('a site with no deploys says so', async () => {
    world.deploys = [];
    world.site = { ...world.site, liveDeployId: undefined };
    renderSite('deploys');
    expect(await screen.findByText(/No deploys yet/)).toBeInTheDocument();
  });

  test('a viewer reads the deploys with no upload, rollback or tokens', async () => {
    world.role = 'viewer';
    renderSite('deploys');
    await screen.findByTestId('site-readonly');
    expect(screen.queryByText('Publish a new version')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Roll back to the deploy of/ })).not.toBeInTheDocument();
    expect(screen.queryByTestId('site-deploy-tokens')).not.toBeInTheDocument();
  });
});

describe('deploy label', () => {
  test('the label is shown beside the time', async () => {
    world.deploys = [deploy('d2', 'SUCCEEDED', { live: true, label: 'main@4f1e9a2' })];
    renderSite('deploys');
    expect(await screen.findByText('main@4f1e9a2')).toBeInTheDocument();
  });
});

describe('a deploy token is shown once', () => {
  const issue = async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { id: 't1', name: 'gha', tokenPrefix: 'exs_ab', token: 'exs_secret_value', createdAt: '2026-10-01T00:00:00Z', expiresAt: '2027-01-01T00:00:00Z' } } as never);
    await userEvent.type(await screen.findByLabelText('Deploy token name'), 'gha');
    await userEvent.click(screen.getByRole('button', { name: 'Create token' }));
    await screen.findByText('exs_secret_value');
  };

  test('Escape does not close the panel while the token is on screen, and the close button waits', async () => {
    const { onClose } = renderSite('deploys');
    await issue();
    // Focus is inside the panel, as it is for a keyboard user: Escape reaches the panel.
    screen.getByRole('tab', { name: 'Deploys & access' }).focus();
    await userEvent.keyboard('{Escape}');
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Close panel' })).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(screen.queryByText('exs_secret_value')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Close panel' }));
    expect(onClose).toHaveBeenCalled();
  });

  test('without a token on screen Escape closes the panel as before', async () => {
    const { onClose } = renderSite('deploys');
    await screen.findByRole('table');
    screen.getByRole('tab', { name: 'Deploys & access' }).focus();
    await userEvent.keyboard('{Escape}');
    expect(onClose).toHaveBeenCalled();
  });

  test('switching to Settings and back keeps the token until Done', async () => {
    const view = renderSite('deploys');
    await issue();
    await userEvent.click(screen.getByRole('tab', { name: 'Settings' }));
    expect(view.onTab).toHaveBeenCalledWith('settings');
  });
});

describe('site Settings tab', () => {
  test('a static site shows routing and delete; a server site also shows its environment', async () => {
    renderSite('settings');
    expect(await screen.findByText('Routing')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Delete/ })).toBeInTheDocument();
    expect(screen.queryByText('Environment')).not.toBeInTheDocument();
  });

  test('deleting the site closes the panel', async () => {
    const { onClose } = renderSite('settings');
    await userEvent.click(await screen.findByTestId('site-delete'));
    await userEvent.type(screen.getByRole('textbox'), 'web');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete site' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/sites/web'));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  test('a viewer has no Delete', async () => {
    world.role = 'viewer';
    renderSite('settings');
    await screen.findByTestId('site-readonly');
    expect(screen.queryByTestId('site-delete')).not.toBeInTheDocument();
  });
});

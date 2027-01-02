import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { renderApp, renderNode, setupApi, world } from './appTabKit';
import { AppSettingsTab } from './AppSettingsTab';
import { hostCertificatePollMs } from '../../../../api/appDomains';
import { DeleteAppCard } from './DeleteAppCard';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const SECRET = { name: 'API_KEY', kind: 'secret', secret: { path: 'p', key: 'API_KEY' } };

beforeEach(() => {
  setupApi();
  world.app = { ...world.app, env: [SECRET], healthCheckPath: '/healthz' };
});

const form = async () => screen.findByRole('form', { name: 'App settings' });

describe('app Settings tab', () => {
  test('shows the source, runtime and resources cards the canvas has', async () => {
    renderApp('settings');
    const f = await form();
    expect(within(f).getByLabelText('Image')).toHaveValue('ghcr.io/me/api:1');
    expect(within(f).getByLabelText('Port the app listens on')).toHaveValue('8080');
    expect(within(f).getByLabelText('Health check path')).toHaveValue('/healthz');
    expect(within(f).getByText('Changes take effect on the next deploy.')).toBeInTheDocument();
    expect(screen.getByText('Resources')).toBeInTheDocument();
  });

  test('Save sends the new image and port with the app version and leaves variables and secrets alone', async () => {
    renderApp('settings');
    const f = await form();
    const image = within(f).getByLabelText('Image');
    await userEvent.clear(image);
    await userEvent.type(image, 'ghcr.io/me/api:2');
    const port = within(f).getByLabelText('Port the app listens on');
    await userEvent.clear(port);
    await userEvent.type(port, '9000');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    const [url, body, config] = vi.mocked(api.patch).mock.calls[0];
    expect(url).toBe('/projects/p1/apps/api');
    expect(body).toMatchObject({ image: 'ghcr.io/me/api:2', port: 9000, env: [{ name: 'API_KEY', kind: 'secret' }] });
    expect(config).toEqual({ headers: { 'If-Match': '3' } });
    expect(api.put).not.toHaveBeenCalled();
    expect(await screen.findByText('Saved. The new settings apply on the next deploy.')).toBeInTheDocument();
  });

  test('a bad port is explained and nothing is sent', async () => {
    renderApp('settings');
    const f = await form();
    const port = within(f).getByLabelText('Port the app listens on');
    await userEvent.clear(port);
    await userEvent.type(port, '70000');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    expect(await within(f).findByText(/between 1 and 65535/)).toBeInTheDocument();
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('an image without a tag is refused with the reason', async () => {
    renderApp('settings');
    const f = await form();
    const image = within(f).getByLabelText('Image');
    await userEvent.clear(image);
    await userEvent.type(image, 'nginx');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    expect(await within(f).findByText(/Add a tag or digest/)).toBeInTheDocument();
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('Discard puts the saved values back', async () => {
    renderApp('settings');
    const f = await form();
    const image = within(f).getByLabelText('Image');
    await userEvent.clear(image);
    await userEvent.type(image, 'other:9');
    await userEvent.click(within(f).getByRole('button', { name: 'Discard' }));
    expect(within(f).getByLabelText('Image')).toHaveValue('ghcr.io/me/api:1');
  });

  test('the server refusal is shown and the form keeps what was typed', async () => {
    vi.mocked(api.patch).mockRejectedValueOnce({ response: { status: 412, data: { error: 'the app changed since you loaded it' } } } as never);
    renderApp('settings');
    const f = await form();
    const check = within(f).getByLabelText('Health check path');
    await userEvent.clear(check);
    await userEvent.type(check, '/ready');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('the app changed since you loaded it')).toBeInTheDocument();
    expect(within(f).getByLabelText('Health check path')).toHaveValue('/ready');
  });

  test('the registry sign-in follows the image: public, or the saved login for its registry', async () => {
    renderApp('settings');
    expect(await screen.findByText(/ghcr\.io has no saved login/)).toBeInTheDocument();
  });

  test('with a saved login for the image registry it says that login is used', async () => {
    world.registries = ['ghcr.io'];
    renderApp('settings');
    expect(await screen.findByText(/Pulls from ghcr\.io with the project's saved login/)).toBeInTheDocument();
  });

  test('resources show the plan size and say larger sizes are not offered', async () => {
    renderApp('settings');
    expect(await screen.findByText(/Larger sizes are not offered yet\. If this one is too small, write to support\./)).toBeInTheDocument();
  });

  test('Delete stays disabled until the app name is typed, then deletes and closes the panel', async () => {
    const { onClose } = renderApp('settings');
    const zone = (await screen.findByText('Delete this app')).closest('section') as HTMLElement;
    const del = within(zone).getByRole('button', { name: 'Delete app' });
    expect(del).toBeDisabled();
    await userEvent.type(within(zone).getByLabelText(/Type api to confirm/), 'ap');
    expect(del).toBeDisabled();
    await userEvent.type(within(zone).getByLabelText(/Type api to confirm/), 'i');
    expect(del).toBeEnabled();
    world.gone = true;
    await userEvent.click(del);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/apps/api', expect.anything()));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  test('deleting an app with a disk sends the disk confirmation', async () => {
    world.app = { ...world.app, disk: { mountPath: '/data', size: '1Gi' } };
    renderApp('settings');
    const zone = (await screen.findByText('Delete this app')).closest('section') as HTMLElement;
    expect(within(zone).getByText(/every file on its disk is erased/i)).toBeInTheDocument();
    await userEvent.type(within(zone).getByLabelText(/Type api to confirm/), 'api');
    await userEvent.click(within(zone).getByRole('button', { name: 'Delete app' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/apps/api', expect.objectContaining({ data: { confirmDeleteDisk: true } })));
  });

  test('a viewer reads the settings with no Save and no Delete', async () => {
    world.role = 'viewer';
    renderApp('settings');
    await screen.findByTestId('app-readonly');
    expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete app' })).not.toBeInTheDocument();
    expect(within(await form()).getByLabelText('Image')).toBeDisabled();
  });
});

describe('AppSettingsTab on its own', () => {
  test('a finished delete tells its caller', async () => {
    const onDeleted = vi.fn();
    renderNode(<AppSettingsTab projectId="p1" app={world.app as never} onDeleted={onDeleted} />);
    const zone = (await screen.findByText('Delete this app')).closest('section') as HTMLElement;
    await userEvent.type(within(zone).getByLabelText(/Type api to confirm/), 'api');
    world.gone = true;
    await userEvent.click(within(zone).getByRole('button', { name: 'Delete app' }));
    await waitFor(() => expect(onDeleted).toHaveBeenCalled());
  });

  test('a refused delete is shown and the caller is not told', async () => {
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'a deploy is running' } } } as never);
    const onDeleted = vi.fn();
    renderNode(<DeleteAppCard app={world.app as never} onDeleted={onDeleted} />);
    await userEvent.type(await screen.findByLabelText(/Type api to confirm/), 'api');
    await userEvent.click(screen.getByRole('button', { name: 'Delete app' }));
    expect(await screen.findByText('a deploy is running')).toBeInTheDocument();
    expect(onDeleted).not.toHaveBeenCalled();
  });
});

describe('what v1 Settings showed and the new tab must too', () => {
  test('the address other apps use inside the project, and the arguments', async () => {
    world.app = { ...world.app, internalPorts: [{ port: 6379, protocol: 'TCP' }], args: ['--port', '8080'] };
    renderApp('settings');
    expect(await screen.findByText('http://api, api:6379')).toBeInTheDocument();
    expect(screen.getByLabelText(/Start command/)).toHaveValue('--port 8080');
  });

  test('an internal service has no http address, only its ports, and no Arguments row when there are none', async () => {
    world.app = { ...world.app, internal: true, port: 0, internalPorts: [{ port: 6379, protocol: 'TCP' }] };
    renderApp('settings');
    expect(await screen.findByText('api:6379')).toBeInTheDocument();
    expect(screen.queryByText(/^Arguments$/)).not.toBeInTheDocument();
  });
});

describe('a persistent disk on an existing app', () => {
  test('ticking it shows the mount path and size, and Save sends the disk', async () => {
    renderApp('settings');
    const f = await form();
    await userEvent.click(within(f).getByRole('checkbox', { name: 'Persistent disk' }));
    expect(within(f).getByLabelText('Mount path')).toHaveValue('/data');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    expect(vi.mocked(api.patch).mock.calls[0][1]).toMatchObject({ disk: { mountPath: '/data', size: '1Gi' } });
  });

  test('a mount path under a system directory is refused with the reason', async () => {
    renderApp('settings');
    const f = await form();
    await userEvent.click(within(f).getByRole('checkbox', { name: 'Persistent disk' }));
    const mount = within(f).getByLabelText('Mount path');
    await userEvent.clear(mount);
    await userEvent.type(mount, '/etc');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    expect(await within(f).findByText(/holds the image's own files/)).toBeInTheDocument();
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('a disk runs one copy, so ticking it brings copies down to 1', async () => {
    world.app = { ...world.app, tier: 'STANDARD', replicas: 2 };
    renderApp('settings');
    const f = await form();
    expect(within(f).getByLabelText('Copies')).toHaveValue('2');
    await userEvent.click(within(f).getByRole('checkbox', { name: 'Persistent disk' }));
    expect(within(f).getByLabelText('Copies')).toHaveValue('1');
  });

  test('an app that already has a disk shows it attached and cannot untick it', async () => {
    world.app = { ...world.app, disk: { mountPath: '/data', size: '2Gi' } };
    renderApp('settings');
    const f = await form();
    expect(within(f).getByRole('checkbox', { name: 'Persistent disk' })).toBeChecked();
    expect(within(f).getByRole('checkbox', { name: 'Persistent disk' })).toBeDisabled();
  });
});

describe('a background version bump', () => {
  const props = { projectId: 'p1', onDeleted: vi.fn() };
  const bumped = () => ({ ...world.app, version: 4, image: 'ghcr.io/me/api:9' }) as never;

  test('keeps what was typed, says the app changed, and offers a reload', async () => {
    const view = renderNode(<AppSettingsTab {...props} app={world.app as never} />);
    const image = await screen.findByLabelText('Image');
    await userEvent.clear(image);
    await userEvent.type(image, 'mine:1');
    view.rerender(<AppSettingsTab {...props} app={bumped()} />);
    expect(await screen.findByText(/The app changed since you opened these settings/)).toBeInTheDocument();
    expect(screen.getByLabelText('Image')).toHaveValue('mine:1');
    await userEvent.click(screen.getByRole('button', { name: 'Reload the app' }));
    expect(screen.getByLabelText('Image')).toHaveValue('ghcr.io/me/api:9');
    expect(screen.queryByText(/The app changed since/)).not.toBeInTheDocument();
  });

  test('saving after a bump sends the version the draft was made from, so the server can refuse it', async () => {
    const view = renderNode(<AppSettingsTab {...props} app={world.app as never} />);
    const image = await screen.findByLabelText('Image');
    await userEvent.clear(image);
    await userEvent.type(image, 'mine:1');
    view.rerender(<AppSettingsTab {...props} app={bumped()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    expect(vi.mocked(api.patch).mock.calls[0][2]).toEqual({ headers: { 'If-Match': '3' } });
  });

  test('no notice when the version has not moved (control)', async () => {
    renderNode(<AppSettingsTab {...props} app={world.app as never} />);
    await screen.findByLabelText('Image');
    expect(screen.queryByText(/The app changed since/)).not.toBeInTheDocument();
  });
});

describe('the public address in Settings (EXC-1035 U21)', () => {
  const serve = (status: string) => {
    const base = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(((url: string) => {
      if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, customDomains: true, features: {} } });
      if (url.endsWith('/apps/api/certificate')) return Promise.resolve({ data: { status } });
      return base(url);
    }) as never);
  };

  test('says the address is not ready for HTTPS while its certificate is being issued', async () => {
    serve('issuing');
    renderApp('settings');
    expect(await screen.findByTestId('host-certificate-wait')).toHaveTextContent('not ready for HTTPS yet');
    expect(screen.getByTestId('address-issuing')).toHaveTextContent('Certificate being issued');
    expect(screen.queryByRole('link', { name: /apps\.example\.com/ })).not.toBeInTheDocument();
  });

  test('says nothing of the kind once the certificate is there', async () => {
    serve('active');
    renderApp('settings');
    expect(await screen.findByTestId('host-certificate')).toHaveTextContent('HTTPS');
    expect(screen.queryByTestId('host-certificate-wait')).not.toBeInTheDocument();
    expect(screen.queryByTestId('address-issuing')).not.toBeInTheDocument();
  });
});

describe('an address whose certificate does not exist yet (EXC-1035 U21)', () => {
  test('is asked about again, so the message appears without a reload', () => {
    expect(hostCertificatePollMs('none', 5000)).toBe(15_000);
    expect(hostCertificatePollMs('issuing', 5000)).toBe(5000);
    expect(hostCertificatePollMs('active', 5000)).toBe(false);
    expect(hostCertificatePollMs(undefined, 5000)).toBe(false);
  });
});

import { describe, test, expect, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { AppForm } from './AppForm';
import type { App } from '../../api/apps';

const existingApp: App = {
  id: 'app-1',
  projectId: 'proj-1',
  name: 'web',
  image: 'nginx:1.27',
  env: [{ name: 'MODE', kind: 'literal', value: 'production' }],
  port: 3000,
  healthCheckPath: '/healthz',
  replicas: 2,
  tier: 'STANDARD',
  status: 'PROVISIONING',
  version: 4,
  createdAt: '',
  updatedAt: '',
};

function renderForm(props: Partial<React.ComponentProps<typeof AppForm>> = {}) {
  const onSubmit = vi.fn();
  render(
    <MemoryRouter>
      <AppForm
        tier="STANDARD"
        databaseName="appdb"
        submitLabel="Create container"
        submitting={false}
        onSubmit={onSubmit}
        onCancel={() => {}}
        {...props}
      />
    </MemoryRouter>,
  );
  return { onSubmit, user: userEvent.setup() };
}

describe('AppForm', () => {
  test('image help says any registry works and links to Registry credentials', () => {
    renderForm({ registryCredentialsHref: '/project/p1/containers#registry-credentials' });
    const field = screen.getByTestId('app-image').parentElement as HTMLElement;
    expect(field.textContent).toContain(
      'An image from any registry, with a tag or digest, e.g. docker.io/you/app:1.0 or ghcr.io/acme/web:1.4.0. For a private registry, add its login under Registry credentials first.',
    );
    expect(screen.getByRole('link', { name: 'Registry credentials' })).toHaveAttribute(
      'href',
      '/project/p1/containers#registry-credentials',
    );
    expect(screen.getByTestId('app-image')).toHaveAttribute('placeholder', 'nginx:1.27');
  });

  test('a size that is too small leads to support, not to a plan nobody can choose', () => {
    renderForm();
    expect(screen.getByText("Set by the project's plan. If it is too small, write to support.")).toBeInTheDocument();
  });

  test('starts with port 8080 and one replica', () => {
    renderForm();
    expect(screen.getByTestId('app-port')).toHaveValue(8080);
    expect(screen.getByTestId('app-replicas')).toHaveValue('1');
  });

  test('asks for an image before anything else can be sent', async () => {
    const { onSubmit, user } = renderForm();
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/enter the image to run/i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('refuses an image without a tag, in plain words', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx');
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/add a tag or digest/i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('names the container after the image until the name is edited', async () => {
    const { user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'ghcr.io/acme/My_Web:1.0');
    expect(screen.getByTestId('app-name')).toHaveValue('my-web');
  });

  test('refuses a port outside 1-65535 and a health path without a leading slash', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    await user.clear(screen.getByTestId('app-port'));
    await user.type(screen.getByTestId('app-port'), '70000');
    await user.type(screen.getByTestId('app-health'), 'healthz');
    await user.click(screen.getByTestId('app-submit'));
    expect(
      screen.getByText(/port must be a whole number between 1 and 65535/i),
    ).toBeInTheDocument();
    expect(screen.getByText(/health check path must start with \//i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('only offers as many replicas as the project size allows', () => {
    renderForm({ tier: 'FREE' });
    const options = Array.from(screen.getByTestId('app-replicas').querySelectorAll('option')).map(
      (o) => o.value,
    );
    expect(options).toEqual(['0', '1']);
  });

  test('shows the size the project plan gives, in plain words', () => {
    renderForm({ tier: 'STANDARD' });
    expect(screen.getByTestId('app-size')).toHaveTextContent(/1 CPU/);
    expect(screen.getByTestId('app-size')).toHaveTextContent(/1 GB/);
  });

  // EXC-555: a fast double click created the container and then showed the plan
  // limit refusal for the second request, so the user thought it had failed.
  test('a double click submits once', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    const form = screen.getByTestId('app-form');
    fireEvent.submit(form);
    fireEvent.submit(form);
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });

  test('refuses blank and duplicate variable names', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    await user.click(screen.getByTestId('env-add'));
    await user.click(screen.getByTestId('env-add'));
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getAllByText(/give the variable a name/i)).toHaveLength(2);
    await user.type(screen.getByTestId('env-name-0'), 'MODE');
    await user.type(screen.getByTestId('env-name-1'), 'MODE');
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/MODE is used twice/i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('sends literal and database variables in the app, and a new secret value separately', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');

    await user.click(screen.getByTestId('env-add'));
    await user.selectOptions(screen.getByTestId('env-kind-0'), 'literal');
    await user.type(screen.getByTestId('env-name-0'), 'MODE');
    await user.type(screen.getByTestId('env-value-0'), 'production');

    await user.click(screen.getByTestId('env-add'));
    await user.type(screen.getByTestId('env-name-1'), 'DATABASE_URL');
    await user.selectOptions(screen.getByTestId('env-kind-1'), 'reference');

    await user.click(screen.getByTestId('env-add'));
    await user.type(screen.getByTestId('env-name-2'), 'API_KEY');
    await user.selectOptions(screen.getByTestId('env-kind-2'), 'secret');
    await user.type(screen.getByTestId('env-secret-value-2'), 'sk_live_123');

    await user.click(screen.getByTestId('env-add'));
    await user.click(screen.getByTestId('env-remove-3'));

    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenCalledWith({
      input: {
        name: 'nginx',
        image: 'nginx:1.27',
        port: 8080,
        internal: false,
        internalPorts: [],
        replicas: 1,
        healthCheckPath: '',
        env: [
          { name: 'MODE', kind: 'literal', value: 'production' },
          {
            name: 'DATABASE_URL',
            kind: 'reference',
            reference: { sourceKind: 'database', sourceName: 'appdb', variable: 'DATABASE_URL' },
          },
        ],
      },
      secrets: [{ name: 'API_KEY', value: 'sk_live_123' }],
    });
  });

  test('a secret value is typed into a masked box', async () => {
    const { user } = renderForm();
    await user.click(screen.getByTestId('env-add'));
    await user.selectOptions(screen.getByTestId('env-kind-0'), 'secret');
    expect(screen.queryByTestId('env-value-0')).not.toBeInTheDocument();
    expect(screen.getByTestId('env-secret-value-0')).toHaveAttribute('type', 'password');
  });

  test('refuses a new secret without a value', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    await user.click(screen.getByTestId('env-add'));
    await user.type(screen.getByTestId('env-name-0'), 'API_KEY');
    await user.selectOptions(screen.getByTestId('env-kind-0'), 'secret');
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/enter the secret value/i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('renaming a stored secret asks for its value again under the new name', async () => {
    const withSecret: App = {
      ...existingApp,
      env: [
        {
          name: 'API_KEY',
          kind: 'secret',
          secret: { path: 'projects/proj-1/apps/app-1/env/API_KEY', key: 'value' },
        },
      ],
    };
    const { onSubmit, user } = renderForm({ initial: withSecret, submitLabel: 'Save' });
    await user.clear(screen.getByTestId('env-name-0'));
    await user.type(screen.getByTestId('env-name-0'), 'STRIPE_KEY');
    expect(screen.getByTestId('env-secret-value-0')).toBeInTheDocument();
    await user.type(screen.getByTestId('env-secret-value-0'), 'sk_1');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenLastCalledWith({
      input: expect.objectContaining({ env: [] }),
      secrets: [{ name: 'STRIPE_KEY', value: 'sk_1' }],
    });
  });

  test('a stored secret shows as set and is only ever replaced, never shown', async () => {
    const withSecret: App = {
      ...existingApp,
      env: [
        {
          name: 'API_KEY',
          kind: 'secret',
          secret: { path: 'projects/proj-1/apps/app-1/env/API_KEY', key: 'value' },
        },
      ],
    };
    const { onSubmit, user } = renderForm({ initial: withSecret, submitLabel: 'Save' });
    expect(screen.getByTestId('env-secret-set-0')).toHaveTextContent('Set');
    expect(screen.queryByTestId('env-secret-value-0')).not.toBeInTheDocument();

    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenLastCalledWith({
      input: expect.objectContaining({ env: withSecret.env }),
      secrets: [],
    });

    await user.click(screen.getByTestId('env-secret-replace-0'));
    expect(screen.getByTestId('env-secret-value-0')).toHaveValue('');
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/enter the secret value/i)).toBeInTheDocument();

    await user.click(screen.getByTestId('env-secret-keep-0'));
    expect(screen.getByTestId('env-secret-set-0')).toBeInTheDocument();
    await user.click(screen.getByTestId('env-secret-replace-0'));
    await user.type(screen.getByTestId('env-secret-value-0'), 'rotated');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenLastCalledWith({
      input: expect.objectContaining({ env: withSecret.env }),
      secrets: [{ name: 'API_KEY', value: 'rotated' }],
    });
  });

  test('refuses a secret value longer than 8 KB', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    await user.click(screen.getByTestId('env-add'));
    await user.type(screen.getByTestId('env-name-0'), 'API_KEY');
    await user.selectOptions(screen.getByTestId('env-kind-0'), 'secret');
    fireEvent.change(screen.getByTestId('env-secret-value-0'), {
      target: { value: 'x'.repeat(8193) },
    });
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/secret value is too long/i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('cannot pick a database connection when the project has no database', async () => {
    const { user } = renderForm({ databaseName: undefined });
    await user.click(screen.getByTestId('env-add'));
    const reference = screen.getByTestId('env-kind-0').querySelector('option[value="reference"]');
    expect(reference).toBeDisabled();
  });

  test('edits an existing container, keeping its values', async () => {
    const { onSubmit, user } = renderForm({ initial: existingApp, submitLabel: 'Save' });
    expect(screen.getByTestId('app-name')).toHaveValue('web');
    await user.clear(screen.getByTestId('app-image'));
    await user.type(screen.getByTestId('app-image'), 'nginx:1.28');
    expect(screen.getByTestId('app-name')).toHaveValue('web');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenCalledWith({
      input: expect.objectContaining({
        image: 'nginx:1.28',
        port: 3000,
        replicas: 2,
        healthCheckPath: '/healthz',
      }),
      secrets: [],
    });
  });

  test('shows the server refusal next to the form', () => {
    renderForm({ serverError: 'project already has an app' });
    expect(screen.getByRole('alert')).toHaveTextContent('project already has an app');
  });

  test('a persistent disk is sent with its mount path and size, and caps copies at one', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'redis:7.4');
    await user.click(screen.getByTestId('app-disk-enabled'));
    expect(screen.getByTestId('app-disk-note')).toHaveTextContent(/one copy/i);
    expect(screen.getByTestId('app-disk-note')).toHaveTextContent(/briefly unavailable/i);
    expect(screen.getByTestId('app-disk-note')).toHaveTextContent('no backup and lives on one server: if that server is lost');
    expect(screen.getByTestId('app-disk-note')).toHaveTextContent('Keep a copy of important files in your database or file storage.');
    expect(screen.getByTestId('app-disk-mount')).toHaveValue('/data');
    const copies = Array.from(
      (screen.getByTestId('app-replicas') as HTMLSelectElement).options,
    ).map((o) => o.value);
    expect(copies).toEqual(['0', '1']);
    await user.clear(screen.getByTestId('app-disk-mount'));
    await user.type(screen.getByTestId('app-disk-mount'), '/var/lib/redis');
    await user.clear(screen.getByTestId('app-disk-size'));
    await user.type(screen.getByTestId('app-disk-size'), '5');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        input: expect.objectContaining({
          replicas: 1,
          disk: { mountPath: '/var/lib/redis', size: '5Gi' },
        }),
      }),
    );
  });

  test('without a disk nothing about one is sent', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit.mock.calls[0][0].input).not.toHaveProperty('disk');
  });

  test('refuses a disk over a system directory and a size that is not whole GiB', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'redis:7.4');
    await user.click(screen.getByTestId('app-disk-enabled'));
    await user.clear(screen.getByTestId('app-disk-mount'));
    await user.type(screen.getByTestId('app-disk-mount'), '/etc');
    await user.clear(screen.getByTestId('app-disk-size'));
    await user.type(screen.getByTestId('app-disk-size'), '0');
    await user.click(screen.getByTestId('app-submit'));
    expect(screen.getByText(/mount the disk at a data directory/i)).toBeInTheDocument();
    expect(screen.getByText(/whole number of GiB/i)).toBeInTheDocument();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  test('an attached disk stays attached; its size grows on the container page', () => {
    renderForm({
      initial: { ...existingApp, replicas: 1, disk: { mountPath: '/data', size: '5Gi' } },
      submitLabel: 'Save',
    });
    expect(screen.getByTestId('app-disk-enabled')).toBeChecked();
    expect(screen.getByTestId('app-disk-enabled')).toBeDisabled();
    expect(screen.getByTestId('app-disk-size')).toBeDisabled();
    expect(screen.getByTestId('app-disk-size')).toHaveValue('5Gi');
  });

  test('saving keeps an attached disk sized in Mi exactly as it is', async () => {
    const { onSubmit, user } = renderForm({
      initial: { ...existingApp, replicas: 1, disk: { mountPath: '/data', size: '500Mi' } },
      submitLabel: 'Save',
    });
    expect(screen.getByTestId('app-disk-size')).toHaveValue('500Mi');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        input: expect.objectContaining({ disk: { mountPath: '/data', size: '500Mi' } }),
      }),
    );
  });

  // EXC-525: the choice between a public web app and an internal service.
  test('an internal service hides the HTTP port and health check and sends its internal port', async () => {
    const { onSubmit, user } = renderForm();
    await user.type(screen.getByTestId('app-image'), 'redis:7.4');
    await user.click(screen.getByTestId('app-exposure-internal'));
    expect(screen.queryByTestId('app-port')).not.toBeInTheDocument();
    expect(screen.queryByTestId('app-health')).not.toBeInTheDocument();
    await user.type(screen.getByTestId('app-internal-ports'), '6379');
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({
        input: expect.objectContaining({
          internal: true,
          port: 0,
          internalPorts: [{ port: 6379, protocol: 'TCP' }],
        }),
      }),
    );
  });

  test('editing an internal service sends its stored health path back, not an empty one', async () => {
    const tunnel: App = {
      ...existingApp,
      internal: true,
      port: 0,
      healthCheckPath: '/ready',
      internalPorts: [{ port: 2000, protocol: 'TCP' }],
    };
    const { onSubmit, user } = renderForm({ initial: tunnel, submitLabel: 'Save' });
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit).toHaveBeenCalledWith(
      expect.objectContaining({ input: expect.objectContaining({ healthCheckPath: '/ready' }) }),
    );
  });

  test('a public web app is the default', () => {
    renderForm();
    expect(screen.getByTestId('app-exposure-public')).toBeChecked();
    expect(screen.getByTestId('app-port')).toBeInTheDocument();
  });
});

describe('AppForm examples', () => {
  test('name, port and variables show example values and the name rule', () => {
    renderForm();
    expect(screen.getByTestId('app-name')).toHaveAttribute('placeholder', 'web');
    expect(screen.getByText(
      '2–50 lowercase letters, digits and hyphens, starting with a letter and ending with a letter or digit.',
    )).toBeInTheDocument();
    expect(screen.getByTestId('app-port')).toHaveAttribute('placeholder', '8080');
  });

  test('the disk fields show an example mount path and size with their rules', async () => {
    const { user } = renderForm();
    await user.click(screen.getByTestId('app-disk-enabled'));
    expect(screen.getByTestId('app-disk-mount')).toHaveAttribute('placeholder', '/data');
    expect(screen.getByText('An absolute path such as /data, not a system directory like /etc or /usr.')).toBeInTheDocument();
    expect(screen.getByTestId('app-disk-size')).toHaveAttribute('placeholder', '10');
    expect(screen.getByText("Whole GiB, from 1 up to the plan's cap.")).toBeInTheDocument();
  });

  test('a variable row shows an example name and value', async () => {
    const { user } = renderForm();
    await user.click(screen.getByTestId('env-add'));
    await user.selectOptions(screen.getByTestId('env-kind-0'), 'literal');
    expect(screen.getByTestId('env-name-0')).toHaveAttribute('placeholder', 'API_BASE_URL');
    expect(screen.getByTestId('env-value-0')).toHaveAttribute('placeholder', 'https://api.example.com');
    expect(screen.getByText(
      'Names are letters, digits and underscores, not starting with a digit; up to 100 variables.',
    )).toBeInTheDocument();
  });

  test('offers the databases picker only when the project has several', async () => {
    renderForm();
    expect(screen.queryByTestId('app-databases')).not.toBeInTheDocument();
  });

  test('binds the app to another database by name', async () => {
    const { onSubmit, user } = renderForm({ databases: ['appdb', 'ledger'] });
    await user.type(screen.getByTestId('app-image'), 'nginx:1.27');
    await user.click(screen.getByLabelText('ledger'));
    await user.click(screen.getByTestId('app-submit'));
    expect(onSubmit.mock.calls[0][0].input.env).toEqual([
      { name: 'LEDGER_DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'ledger', variable: 'DATABASE_URL' } },
    ]);
  });
});

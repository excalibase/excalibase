import { describe, test, expect, vi } from 'vitest';
import { useState } from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AddServiceDialog } from './AddServiceDialog';
import { AppStep } from './AppStep';
import { api } from '../../../../api/client';
import type { ProjectServices } from '../useProjectServices';
import type { AddKind } from './addModel';

vi.mock('../../../trust/VerifyAccountCard', () => ({ VerifyAccountCard: () => null }));
vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));
const app = { id: 'api', projectId: 'p1', name: 'api', image: 'x', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'PROVISIONING', version: 1 };

function open(ui: React.ReactNode) {
  vi.clearAllMocks();
  vi.mocked(api.get).mockResolvedValue({ data: [] } as never);
  vi.mocked(api.post).mockResolvedValue({ data: app } as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter>{ui}</MemoryRouter></QueryClientProvider>);
}
const step = () => open(<AppStep projectId="p1" name="api" databaseName="appdb" onBack={vi.fn()} onCancel={vi.fn()} onCreated={vi.fn()} onPartial={vi.fn()} onDeployFailed={vi.fn()} />);
const creates = () => vi.mocked(api.post).mock.calls.filter(([url]) => String(url).endsWith('/apps/'));
const deploy = () => userEvent.click(screen.getByRole('button', { name: 'Deploy app' }));
const image = () => userEvent.type(screen.getByLabelText('Image'), 'nginx:1.27');

describe('nothing typed on the new app form is lost', () => {
  test('name and value, no click on Add variable: sent', async () => {
    step(); await image();
    await userEvent.type(screen.getByLabelText('New variable name'), 'LOG_LEVEL');
    await userEvent.type(screen.getByLabelText('New variable value'), 'debug');
    await deploy();
    await waitFor(() => expect(creates()).toHaveLength(1));
    expect(creates()[0][1]).toMatchObject({ env: [{ name: 'LOG_LEVEL', value: 'debug' }] });
  });
  test('a value without a name: says so, nothing is deployed', async () => {
    step(); await image();
    await userEvent.type(screen.getByLabelText('New variable value'), 'debug');
    await deploy();
    expect(await screen.findByText('Give the variable a name.')).toBeInTheDocument();
    expect(creates()).toHaveLength(0);
  });
  test('Add variable with a value and no name: says so', async () => {
    step();
    await userEvent.type(screen.getByLabelText('New variable value'), 'debug');
    await userEvent.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(await screen.findByText('Give the variable a name.')).toBeInTheDocument();
  });
  test('a reference picked before the name: kept, and sent with the name typed after it', async () => {
    step(); await image();
    await userEvent.selectOptions(screen.getByLabelText('Reference'), 'DATABASE_URL');
    await userEvent.type(screen.getByLabelText('New variable name'), 'MY_DB');
    await deploy();
    await waitFor(() => expect(creates()).toHaveLength(1));
    expect(creates()[0][1]).toMatchObject({ env: [{ name: 'MY_DB', kind: 'reference', reference: { variable: 'DATABASE_URL' } }] });
  });
  test('a reference picked and no name at all: says so, nothing is deployed', async () => {
    step(); await image();
    await userEvent.selectOptions(screen.getByLabelText('Reference'), 'DATABASE_URL');
    await deploy();
    expect(await screen.findByText('Give the variable a name.')).toBeInTheDocument();
    expect(creates()).toHaveLength(0);
  });
  test('a typed row with a bad name or an empty secret: the reason is on the screen', async () => {
    step(); await image();
    await userEvent.type(screen.getByLabelText('New variable name'), 'API_KEY');
    await deploy();
    expect(await screen.findByText('Enter the secret value.')).toBeInTheDocument();
    expect(creates()).toHaveLength(0);
  });
  test('empty fields and no variable at all: deploys as today', async () => {
    step(); await image(); await deploy();
    await waitFor(() => expect(creates()).toHaveLength(1));
    expect(creates()[0][1]).toMatchObject({ env: [] });
  });
  test('two fast clicks on Deploy app: one app', async () => {
    step(); await image();
    await userEvent.type(screen.getByLabelText('New variable name'), 'A');
    let answer: (value: unknown) => void = () => {};
    vi.mocked(api.post).mockImplementation(() => new Promise((resolve) => { answer = resolve; }) as never);
    await userEvent.dblClick(screen.getByRole('button', { name: 'Deploy app' }));
    await new Promise((r) => setTimeout(r, 100));
    expect(creates()).toHaveLength(1);
    answer({ data: app });
  });
  test('Back and Continue again: what was typed is still there', async () => {
    const services = { project: { projectId: 'p1', noDatabase: false } as never, database: { databaseName: 'appdb' } as never, apps: [], sites: [], buckets: [], functions: [], appHosting: true, sitesOn: false, storageOffered: false, functionsOffered: false, canDevelop: true, canAdmin: true, loading: false, error: null } as ProjectServices;
    const Host = () => {
      const [at, setAt] = useState<{ kind: AddKind; step: 1 | 2 }>({ kind: 'app', step: 1 });
      return <AddServiceDialog projectId="p1" services={services} kind={at.kind} step={at.step} onChange={(kind, s) => setAt({ kind, step: s })} onClose={vi.fn()} onCreated={vi.fn()} />;
    };
    open(<Host />);
    await userEvent.type(screen.getByRole('textbox'), 'api');
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }));
    await image();
    await userEvent.type(screen.getByLabelText(/Start command/), 'node s.js');
    await userEvent.type(screen.getByLabelText('New variable name'), 'LOG_LEVEL');
    await userEvent.click(screen.getAllByRole('button', { name: 'Back' }).at(-1)!);
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }));
    expect(screen.getByLabelText('Image')).toHaveValue('nginx:1.27');
    expect(screen.getByLabelText(/Start command/)).toHaveValue('node s.js');
    expect(screen.getByLabelText('New variable name')).toHaveValue('LOG_LEVEL');
    await userEvent.click(screen.getAllByRole('button', { name: 'Back' }).at(-1)!);
    await userEvent.type(screen.getByRole('textbox'), '-two');
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }));
    await deploy();
    await waitFor(() => expect(creates()[0]?.[1]).toMatchObject({ name: 'api-two', image: 'nginx:1.27', args: ['node', 's.js'] }));
  });
});

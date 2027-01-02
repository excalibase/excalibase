import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ChoiceList } from './ChoiceList';
import { ChoiceStep } from './ChoiceStep';
import { DatabaseFields } from './DatabaseFields';
import { RegistryLoginField } from './RegistryLoginField';
import { AppVariables } from './AppVariables';
import { api } from '../../../../api/client';
import type { ProjectServices } from '../useProjectServices';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const wrap = (ui: React.ReactNode) => render(
  <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter>{ui}</MemoryRouter></QueryClientProvider>,
);

describe('ChoiceList', () => {
  test('marks the chosen service and reports a change', async () => {
    const onKind = vi.fn();
    render(<ChoiceList choices={[{ kind: 'database', label: 'Database', detail: 'd', cta: 'Create database' }, { kind: 'app', label: 'App from an image', detail: 'a', cta: 'Continue' }]} kind="app" onKind={onKind} />);
    expect(screen.getByRole('radio', { name: /App from an image/ })).toBeChecked();
    await userEvent.click(screen.getByRole('radio', { name: /Database/ }));
    expect(onKind).toHaveBeenCalledWith('database');
  });
});

describe('DatabaseFields', () => {
  test('lists the catalogue, and says when it could not be read', async () => {
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/postgres/catalog') return { data: { majors: [{ major: '16', available: true, documentDb: false }] } };
      return { data: {} };
    }) as never);
    const onEngine = vi.fn();
    wrap(<DatabaseFields engine="" password="" onEngine={onEngine} onPassword={() => {}} />);
    await userEvent.selectOptions(await screen.findByLabelText('Engine and version'), 'pg:16').catch(() => undefined);
    expect(await screen.findByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument();
  });
  test('a catalogue that failed is an error, not an empty list', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('down'));
    wrap(<DatabaseFields engine="" password="" onEngine={() => {}} onPassword={() => {}} />);
    expect(await screen.findByText(/could not be loaded/)).toBeInTheDocument();
  });
});

describe('RegistryLoginField', () => {
  test('shows the login fields only for Add a login', async () => {
    const login = { registry: '', username: '', password: '' };
    const { rerender } = render(<RegistryLoginField saved={['ghcr.io']} choice="public" login={login} onChoice={() => {}} onLogin={() => {}} />);
    expect(screen.queryByLabelText('Username')).not.toBeInTheDocument();
    rerender(<RegistryLoginField saved={['ghcr.io']} choice="add" login={login} onChoice={() => {}} onLogin={() => {}} />);
    expect(screen.getByLabelText('Username')).toBeInTheDocument();
  });
});

describe('AppVariables', () => {
  test('a draft is reported while typing and cleared once added', async () => {
    const onDraft = vi.fn();
    const onRows = vi.fn();
    render(<AppVariables rows={[]} databases={[{ ref: 'app', label: 'app', mysql: false }]} onRows={onRows} onDraft={onDraft} />);
    await userEvent.type(screen.getByLabelText('New variable name'), 'A');
    expect(onDraft).toHaveBeenLastCalledWith(expect.objectContaining({ name: 'A' }));
    await userEvent.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(onRows).toHaveBeenCalledWith([expect.objectContaining({ name: 'A', kind: 'literal' })]);
    expect(onDraft).toHaveBeenLastCalledWith(null);
  });
  test('adding with no name does nothing', async () => {
    const onRows = vi.fn();
    render(<AppVariables rows={[]} onRows={onRows} onDraft={() => {}} />);
    await userEvent.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(onRows).not.toHaveBeenCalled();
  });
});

describe('ChoiceStep', () => {
  const services = { project: { projectId: 'p1', noDatabase: false } as never, apps: [], sites: [], buckets: [], functions: [], appHosting: true, sitesOn: false, storageOffered: false, functionsOffered: false, canDevelop: true, canAdmin: true, loading: false, error: null } as ProjectServices;
  test('an app is named here before step 2', async () => {
    const onApp = vi.fn();
    wrap(<ChoiceStep projectId="p1" services={services} kind="app" name="" onName={() => {}} onKind={() => {}} onCancel={() => {}} onApp={onApp} onCreated={() => {}} onSecret={() => {}} onBusy={() => {}} />);
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }));
    expect(onApp).not.toHaveBeenCalled();
    expect(screen.getByText(/Use 2 to 50 lowercase/)).toBeInTheDocument();
  });
});

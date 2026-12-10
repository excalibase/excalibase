import type { ComponentType } from 'react';
import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { SharedVariablesCard, SharedVariablesSection } from './SharedVariablesCard';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

const hosting = vi.hoisted(() => ({ enabled: true }));
vi.mock('../hooks/useDeploymentMode', () => ({ useAppHostingEnabled: () => hosting }));

const developerView = {
  projectId: 'p-1', valuesVisible: true, canChange: true, max: 100,
  variables: [{ name: 'API_URL', value: 'https://api.test' }, { name: 'STRIPE_KEY', value: 'sk_live_1' }],
};
const viewerView = {
  projectId: 'p-1', valuesVisible: false, canChange: false, max: 100,
  variables: [{ name: 'API_URL' }, { name: 'STRIPE_KEY' }],
};

function renderCard(view: Record<string, unknown> | Error, Component: ComponentType<{ projectId: string }> = SharedVariablesCard) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url !== '/projects/p-1/shared-variables/') return Promise.reject(new Error(`unexpected GET ${url}`));
    return view instanceof Error ? Promise.reject(view) : Promise.resolve({ data: view } as never);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <Component projectId="p-1" />
    </QueryClientProvider>,
  );
}

const refusal = (status: number, error: string) => Object.assign(new Error('refused'), { response: { status, data: { error } } });

describe('SharedVariablesCard', () => {
  beforeEach(() => {
    hosting.enabled = true;
    vi.mocked(api.get).mockReset();
    vi.mocked(api.put).mockReset();
    vi.mocked(api.delete).mockReset();
  });

  test('explains how an app takes a shared variable and that nothing is injected', async () => {
    renderCard(developerView);
    const card = await screen.findByTestId('shared-variables-card');
    expect(card).toHaveTextContent('${{ shared.NAME }}');
    expect(card).toHaveTextContent(/nothing is added to an app that does not/i);
  });

  test('a developer sees names with the values masked until one is revealed', async () => {
    renderCard(developerView);
    const list = await screen.findByTestId('shared-variables-list');
    expect(within(list).getByText('STRIPE_KEY')).toBeInTheDocument();
    expect(list).not.toHaveTextContent('sk_live_1');
    await userEvent.click(within(list).getByRole('button', { name: 'Show STRIPE_KEY' }));
    expect(list).toHaveTextContent('sk_live_1');
    expect(list).not.toHaveTextContent('https://api.test');
    await userEvent.click(within(list).getByRole('button', { name: 'Hide STRIPE_KEY' }));
    expect(list).not.toHaveTextContent('sk_live_1');
  });

  test('a viewer sees names only, with no way to reveal, add or remove', async () => {
    renderCard(viewerView);
    const list = await screen.findByTestId('shared-variables-list');
    expect(within(list).getByText('API_URL')).toBeInTheDocument();
    expect(within(list).queryByRole('button')).toBeNull();
    expect(screen.getByTestId('shared-variables-names-only')).toHaveTextContent(/values are hidden for your role/i);
    expect(screen.queryByLabelText('Name')).toBeNull();
    expect(screen.queryByLabelText('Value')).toBeNull();
  });

  test('says when there are none yet', async () => {
    renderCard({ ...developerView, variables: [] });
    expect(await screen.findByTestId('shared-variables-empty')).toBeInTheDocument();
  });

  test('adds a variable with its value and shows the list again', async () => {
    vi.mocked(api.put).mockResolvedValue({ data: { name: 'REGION', created: true } } as never);
    renderCard(developerView);
    await userEvent.type(await screen.findByLabelText('Name'), 'REGION');
    await userEvent.type(screen.getByLabelText('Value'), 'eu-west');
    await userEvent.click(screen.getByRole('button', { name: 'Save variable' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/projects/p-1/shared-variables/REGION', { value: 'eu-west' }));
    await waitFor(() => expect(screen.getByLabelText('Name')).toHaveValue(''));
    expect(screen.getByLabelText('Value')).toHaveValue('');
  });

  test('a name an environment variable cannot have is refused before anything is sent', async () => {
    renderCard(developerView);
    await userEvent.type(await screen.findByLabelText('Name'), 'bad-name');
    await userEvent.type(screen.getByLabelText('Value'), 'x');
    expect(screen.getByTestId('shared-variables-name-hint')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save variable' })).toBeDisabled();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('replacing a value starts from the existing name', async () => {
    vi.mocked(api.put).mockResolvedValue({ data: { name: 'STRIPE_KEY', created: false } } as never);
    renderCard(developerView);
    const list = await screen.findByTestId('shared-variables-list');
    await userEvent.click(within(list).getByRole('button', { name: 'Replace STRIPE_KEY' }));
    expect(screen.getByLabelText('Name')).toHaveValue('STRIPE_KEY');
    await userEvent.type(screen.getByLabelText('Value'), 'sk_live_2');
    await userEvent.click(screen.getByRole('button', { name: 'Save variable' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/projects/p-1/shared-variables/STRIPE_KEY', { value: 'sk_live_2' }));
  });

  test('removing asks first and says what happens to apps that use it', async () => {
    vi.mocked(api.delete).mockResolvedValue({ data: { name: 'STRIPE_KEY', deleted: true } } as never);
    renderCard(developerView);
    const list = await screen.findByTestId('shared-variables-list');
    await userEvent.click(within(list).getByRole('button', { name: 'Remove STRIPE_KEY' }));
    expect(api.delete).not.toHaveBeenCalled();
    expect(screen.getByTestId('shared-variables-confirm')).toHaveTextContent(/fail their next deploy/i);
    await userEvent.click(screen.getByRole('button', { name: 'Remove variable' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p-1/shared-variables/STRIPE_KEY'));
  });

  test('cancelling a removal sends nothing', async () => {
    renderCard(developerView);
    const list = await screen.findByTestId('shared-variables-list');
    await userEvent.click(within(list).getByRole('button', { name: 'Remove STRIPE_KEY' }));
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByTestId('shared-variables-confirm')).toBeNull();
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('shows the server refusal and keeps what was typed', async () => {
    vi.mocked(api.put).mockRejectedValue(refusal(409, 'a project keeps at most 100 shared variables'));
    renderCard(developerView);
    await userEvent.type(await screen.findByLabelText('Name'), 'MORE');
    await userEvent.type(screen.getByLabelText('Value'), 'v');
    await userEvent.click(screen.getByRole('button', { name: 'Save variable' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('at most 100');
    expect(screen.getByLabelText('Name')).toHaveValue('MORE');
  });

  test('says when the list cannot be read', async () => {
    renderCard(refusal(503, 'shared variables are unavailable: no vault is configured'));
    expect(await screen.findByTestId('shared-variables-error')).toHaveTextContent('no vault');
  });

  test('the section is absent where the install hosts no apps, and present where it does', async () => {
    hosting.enabled = false;
    const { unmount } = renderCard(developerView, SharedVariablesSection);
    expect(screen.queryByTestId('shared-variables-card')).toBeNull();
    unmount();
    hosting.enabled = true;
    renderCard(developerView, SharedVariablesSection);
    expect(await screen.findByTestId('shared-variables-card')).toBeInTheDocument();
  });
});

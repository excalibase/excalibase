import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AppPreviews } from './AppPreviews';
import { AppPreviewVariables } from './AppPreviewVariables';
import { api } from '../../api/client';
import type { AppPreviewSettings } from '../../api/appPreviews';

vi.mock('../../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

const BASE = '/projects/proj-1/apps/app-1/previews';

const preview = {
  id: 'pv-1',
  appId: 'app-1',
  number: 7,
  hostname: 'pv--abcdefghijklmnop.apps.example.test',
  status: 'READY',
  commitSha: '2222222222222222222222222222222222222222',
  createdAt: '2026-12-01T10:00:00Z',
  updatedAt: '2026-12-01T10:05:00Z',
  expiresAt: new Date(Date.now() + 5 * 86_400_000).toISOString(),
};

const overview = (extra: Partial<AppPreviewSettings> = {}): AppPreviewSettings => ({
  mode: 'pull-requests',
  secrets: false,
  apiAccess: false,
  publicLinks: false,
  previews: [preview as never],
  used: 1,
  max: 3,
  ...extra,
});

function serve(data: AppPreviewSettings | Error, featureOn = true) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config')
      return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { apppreviews: featureOn } } } as never);
    if (url === '/projects/proj-1/apps/app-1') return Promise.resolve({ data: { id: 'app-1', env: [] } } as never);
    if (url === BASE) return data instanceof Error ? Promise.reject(data) : Promise.resolve({ data } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderCard({ canDevelop = true, canAdmin = false } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return {
    client,
    ...render(
      <QueryClientProvider client={client}>
        <AppPreviews projectId="proj-1" appId="app-1" canDevelop={canDevelop} canAdmin={canAdmin} />
        <AppPreviewVariables projectId="proj-1" appId="app-1" canAdmin={canAdmin} />
      </QueryClientProvider>,
    ),
  };
}

const refusal = (status: number, error: string) => ({ response: { status, data: { error } } });

beforeEach(() => vi.resetAllMocks());

describe('AppPreviews', () => {
  test('is hidden while the feature is off and asks nothing of the previews API', async () => {
    serve(overview(), false);
    renderCard();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await Promise.all(vi.mocked(api.get).mock.results.map((result) => result.value));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByTestId('app-previews')).toBeNull();
    expect(api.get).not.toHaveBeenCalledWith(BASE);
  });

  test('lists a preview with its link, pull request, status, commit, expiry and the plan use', async () => {
    serve(overview());
    renderCard();
    const link = await screen.findByRole('link', { name: preview.hostname });
    expect(link).toHaveAttribute('href', `https://${preview.hostname}`);
    expect(link).toHaveAttribute('target', '_blank');
    expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    expect(screen.getByText('Pull request #7')).toBeTruthy();
    expect(screen.getByText(/Ready/)).toBeTruthy();
    expect(screen.getByText(/2222222/)).toBeTruthy();
    const day = new Date(preview.expiresAt).toLocaleDateString();
    expect(screen.getByText(new RegExp(`removed on ${day} unless pushed to`))).toBeTruthy();
    expect(screen.getByTestId('app-previews-usage').textContent).toBe('1 of 3 previews in use across the project');
  });

  test('shows a spinner, and no empty or error text, until the previews arrive', async () => {
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config')
        return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { apppreviews: true } } } as never);
      return new Promise(() => {});
    });
    renderCard();
    const card = await screen.findByTestId('app-previews');
    expect(within(card).getByRole('status', { name: 'Loading' })).toBeInTheDocument();
    expect(screen.queryByTestId('app-previews-empty')).toBeNull();
    expect(screen.queryByTestId('app-previews-error')).toBeNull();
  });

  test('says so when there are no previews, and when they could not be loaded', async () => {
    serve(overview({ previews: [], used: 0 }));
    const first = renderCard();
    expect(await screen.findByTestId('app-previews-empty')).toBeTruthy();
    first.unmount();
    serve(new Error('boom'));
    renderCard();
    const failure = await screen.findByTestId('app-previews-error');
    expect(failure.textContent).toContain('Previews could not be loaded');
    expect(failure.textContent).not.toContain('boom');
  });

  test('a Developer turns previews off and on; a viewer cannot change the mode', async () => {
    serve(overview());
    vi.mocked(api.put).mockResolvedValue({ data: { mode: 'off' } } as never);
    const first = renderCard();
    const select = await screen.findByTestId('app-preview-mode');
    await userEvent.setup().selectOptions(select, 'off');
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(`${BASE}/mode`, { mode: 'off' }));
    // The save answers the settings only: the list must survive the merge.
    expect(await screen.findByTestId('app-preview-pv-1')).toBeTruthy();
    first.unmount();
    renderCard({ canDevelop: false });
    expect(await screen.findByTestId('app-preview-mode')).toBeDisabled();
  });

  test('Remove asks first, sends the delete on confirm and a cancel sends nothing', async () => {
    serve(overview());
    vi.mocked(api.delete).mockResolvedValue({ data: undefined } as never);
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: /Remove the preview of pull request #7/ }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(api.delete).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: /Remove the preview of pull request #7/ }));
    expect(api.delete).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: 'Confirm remove' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${BASE}/pv-1`));
  });

  test('a removal the server refuses shows the server message', async () => {
    serve(overview());
    vi.mocked(api.delete).mockRejectedValue(refusal(409, 'this preview is being removed; push again once it is gone'));
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: /Remove the preview of pull request #7/ }));
    await user.click(screen.getByRole('button', { name: 'Confirm remove' }));
    expect((await screen.findByTestId('app-preview-remove-error')).textContent).toBe(
      'this preview is being removed; push again once it is gone',
    );
  });

  test('a viewer sees the list but no Remove button and never a variable value', async () => {
    serve(overview({ variables: [{ name: 'MODE', from: 'own', kind: 'literal' }] }));
    renderCard({ canDevelop: false, canAdmin: false });
    await screen.findByTestId('app-preview-pv-1');
    expect(screen.queryByRole('button', { name: /Remove the preview/ })).toBeNull();
    expect(screen.queryByTestId('app-preview-access')).toBeNull();
    expect(screen.queryByLabelText('Variable value')).toBeNull();
  });

  test('a removing preview offers no Remove and shows no expiry', async () => {
    const { expiresAt: _gone, ...going } = preview;
    serve(overview({ previews: [{ ...going, status: 'REMOVING' } as never] }));
    renderCard();
    await screen.findByText(/Removing/);
    expect(screen.queryByRole('button', { name: /Remove the preview/ })).toBeNull();
    expect(screen.queryByText(/removed on|due for removal/)).toBeNull();
  });

  test('an expiry that has passed says the preview is due for removal', async () => {
    serve(overview({ previews: [{ ...preview, expiresAt: new Date(Date.now() - 86_400_000).toISOString() } as never] }));
    renderCard();
    expect(await screen.findByText(/due for removal/)).toBeTruthy();
    expect(screen.queryByText(/removed on/)).toBeNull();
  });

  test('the confirm is a named group, focuses Cancel, and Cancel hands focus back to Remove', async () => {
    serve(overview());
    renderCard();
    const user = userEvent.setup();
    const remove = await screen.findByRole('button', { name: /Remove the preview of pull request #7/ });
    await user.click(remove);
    const group = screen.getByRole('group', { name: 'Confirm removing the preview of pull request #7' });
    expect(group).toBeTruthy();
    const cancel = screen.getByRole('button', { name: 'Cancel' });
    await waitFor(() => expect(cancel).toHaveFocus());
    expect(screen.getByRole('alert').textContent).toMatch(/link stops working/);
    await user.click(cancel);
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Remove the preview of pull request #7/ })).toHaveFocus(),
    );
  });

  // After Confirm the button that had focus goes away, so focus must land somewhere stable.
  describe('focus after a confirmed removal', () => {
    async function confirmRemoval(after: AppPreviewSettings, failWith?: unknown) {
      serve(overview());
      if (failWith) vi.mocked(api.delete).mockRejectedValue(failWith);
      else
        vi.mocked(api.delete).mockImplementation(async () => {
          serve(after);
          return { data: undefined } as never;
        });
      renderCard();
      const user = userEvent.setup();
      await user.click(await screen.findByRole('button', { name: /Remove the preview of pull request #7/ }));
      await user.click(screen.getByRole('button', { name: 'Confirm remove' }));
    }

    test('success with the row gone: the Previews heading', async () => {
      await confirmRemoval(overview({ previews: [], used: 0 }));
      await screen.findByTestId('app-previews-empty');
      await waitFor(() => expect(screen.getByRole('heading', { name: 'Previews' })).toHaveFocus());
    });

    test('success with the row now REMOVING: the Previews heading', async () => {
      await confirmRemoval(overview({ previews: [{ ...preview, status: 'REMOVING', expiresAt: undefined } as never] }));
      await screen.findByText(/Removing/);
      await waitFor(() => expect(screen.getByRole('heading', { name: 'Previews' })).toHaveFocus());
    });

    test('a 409: back on that row\'s Remove', async () => {
      await confirmRemoval(overview(), refusal(409, 'this preview is being removed; push again once it is gone'));
      await screen.findByTestId('app-preview-remove-error');
      await waitFor(() =>
        expect(screen.getByRole('button', { name: /Remove the preview of pull request #7/ })).toHaveFocus(),
      );
    });
  });

  test('a refetch with the confirm open leaves focus where the person put it', async () => {
    serve(overview());
    const { client } = renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: /Remove the preview of pull request #7/ }));
    const confirm = screen.getByRole('button', { name: 'Confirm remove' });
    confirm.focus();
    expect(confirm).toHaveFocus();
    serve(overview({ used: 2 }));
    await client.invalidateQueries({ queryKey: ['app-previews', 'proj-1', 'app-1'] });
    await screen.findByText('2 of 3 previews in use across the project');
    expect(confirm).toHaveFocus();
  });

  test('while one removal is pending the other rows cannot start theirs, and a new confirm clears the old error', async () => {
    const second = { ...preview, id: 'pv-2', number: 8, hostname: 'pv--second.apps.example.test' };
    serve(overview({ previews: [preview as never, second as never], used: 2 }));
    let finish: () => void = () => {};
    vi.mocked(api.delete).mockImplementationOnce(() => new Promise((resolve) => { finish = () => resolve({ data: undefined } as never); }));
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: /Remove the preview of pull request #7/ }));
    await user.click(screen.getByRole('button', { name: 'Confirm remove' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(screen.getByRole('button', { name: /Remove the preview of pull request #8/ })).toBeDisabled();
    finish();
    await waitFor(() => expect(screen.getByRole('button', { name: /Remove the preview of pull request #8/ })).toBeEnabled());
  });

  test('opening another confirm clears the last removal error', async () => {
    const second = { ...preview, id: 'pv-2', number: 8, hostname: 'pv--second.apps.example.test' };
    serve(overview({ previews: [preview as never, second as never], used: 2 }));
    vi.mocked(api.delete).mockRejectedValue(refusal(409, 'this preview is being removed; push again once it is gone'));
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: /Remove the preview of pull request #7/ }));
    await user.click(screen.getByRole('button', { name: 'Confirm remove' }));
    await screen.findByTestId('app-preview-remove-error');
    await user.click(screen.getByRole('button', { name: /Remove the preview of pull request #8/ }));
    expect(screen.queryByTestId('app-preview-remove-error')).toBeNull();
  });

  test('an Admin sees the opt-ins with what each opens, and saving keeps forks out', async () => {
    serve(overview());
    vi.mocked(api.put).mockResolvedValue({ data: overview({ apiAccess: true }) } as never);
    renderCard({ canAdmin: true });
    const box = await screen.findByRole('checkbox', { name: /call this project/ });
    expect(screen.getByText(/reach the production API/)).toBeTruthy();
    expect(screen.getByText(/kept out of search engines/)).toBeTruthy();
    await userEvent.setup().click(box);
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${BASE}/access`, { secrets: false, apiAccess: true, publicLinks: false }),
    );
    expect(screen.getByRole('link', { name: 'Preview variables' })).toHaveAttribute('href', '#app-preview-variables');
  });

  test('the shared-secret warning still shows beside the variables an Admin edits', async () => {
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config')
        return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { apppreviews: true } } } as never);
      if (url === '/projects/proj-1/apps/app-1')
        return Promise.resolve({ data: { id: 'app-1', env: [{ name: 'STRIPE_KEY', kind: 'secret' }] } } as never);
      return Promise.resolve({ data: overview() } as never);
    });
    renderCard({ canAdmin: true });
    const user = userEvent.setup();
    await user.type(await screen.findByLabelText('Variable name'), 'STRIPE_KEY');
    await user.selectOptions(screen.getByLabelText('Where the value comes from'), 'app');
    expect(await screen.findByTestId('app-preview-secret-warning')).toBeTruthy();
  });

  test('with the API access opt-in on, each preview says whether its address is on the CORS list', async () => {
    serve(
      overview({
        apiAccess: true,
        previews: [
          { ...preview, id: 'pv-1', number: 7, apiAccess: 'applied' },
          { ...preview, id: 'pv-2', number: 8, apiAccess: 'not applied' },
        ] as never,
      }),
    );
    renderCard({ canAdmin: false });
    expect(await screen.findByTestId('app-preview-api-access-pv-1')).toHaveTextContent('API access: applied');
    expect(screen.getByTestId('app-preview-api-access-pv-2')).toHaveTextContent('API access: not applied');
  });

  test('with the opt-in off, or a status the server could not read, no API access note is shown', async () => {
    serve(overview({ apiAccess: false, previews: [{ ...preview, apiAccess: 'not applied' }] as never }));
    const first = renderCard();
    await screen.findByTestId('app-preview-pv-1');
    expect(screen.queryByTestId('app-preview-api-access-pv-1')).toBeNull();
    first.unmount();
    serve(overview({ apiAccess: true, previews: [preview as never] }));
    renderCard();
    await screen.findByTestId('app-preview-pv-1');
    expect(screen.queryByTestId('app-preview-api-access-pv-1')).toBeNull();
  });
});

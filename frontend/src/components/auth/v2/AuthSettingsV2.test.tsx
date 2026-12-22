import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthSettingsV2 } from './AuthSettingsV2';
import { api } from '../../../api/client';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), put: vi.fn() } }));

const SETTINGS_PATH = '/projects/p1/auth-settings';

function renderPage(settings: unknown, features: Record<string, boolean> = {}) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === SETTINGS_PATH) {
      if (settings === 'fail') throw { response: { status: 500, data: { error: 'down' } } };
      return { data: settings };
    }
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } };
    if (url === '/projects/p1/auth-providers') return { data: { providers: [] } };
    if (url === '/projects/p1/auth-hooks') return { data: { secretSet: false, canChange: true, hooks: [] } };
    return { data: [] };
  }) as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/auth/settings']}>
        <Routes><Route path="/project/:projectId/auth/settings" element={<AuthSettingsV2 />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('AuthSettingsV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('is a page with a heading and the site URL form, saved to the same route as v1', async () => {
    renderPage({ siteUrl: 'https://app.example.com', requireEmailVerification: false });
    expect(screen.getByRole('heading', { level: 1, name: 'Auth settings' })).toBeInTheDocument();
    const site = (await screen.findByLabelText('Site URL')) as HTMLInputElement;
    expect(site.value).toBe('https://app.example.com');
    await userEvent.clear(site);
    await userEvent.type(site, 'https://new.example.com');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(SETTINGS_PATH, { siteUrl: 'https://new.example.com', requireEmailVerification: false }));
    expect(await screen.findByTestId('auth-settings-saved')).toBeInTheDocument();
  });

  test('warns when no site URL is set and refuses verification without one', async () => {
    renderPage({ siteUrl: '', requireEmailVerification: false });
    expect(await screen.findByTestId('site-url-warning')).toBeInTheDocument();
    await userEvent.click(screen.getByLabelText(/Require email verification/));
    expect(screen.getByTestId('verification-needs-url')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
  });

  test('says so when the settings cannot be loaded', async () => {
    renderPage('fail');
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load the auth settings.');
    expect(screen.queryByLabelText('Site URL')).not.toBeInTheDocument();
  });

  test('with the guest feature on, the guest card replaces the allow-new-users switch', async () => {
    renderPage({ siteUrl: 'https://a.example.com', requireEmailVerification: false }, { authguest: true });
    await screen.findByLabelText('Site URL');
    await waitFor(() => expect(screen.queryByTestId('allow-new-users-card')).not.toBeInTheDocument());
  });
});

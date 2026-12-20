import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { SshKeyConfirmPage } from './SshKeyConfirmPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { afterSignInPath } from '../utils/afterSignIn';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const feature = vi.hoisted(() => ({ on: true }));
vi.mock('../hooks/useDeploymentMode', () => ({ useFeatureEnabled: () => ({ enabled: feature.on, isLoading: false }) }));

function HashProbe() {
  return <output data-testid="hash">{useLocation().hash}</output>;
}

function open(hash: string) {
  return render(
    <MemoryRouter initialEntries={[{ pathname: '/account/ssh-keys/confirm', hash }]}>
      <Routes>
        <Route path="/account/ssh-keys/confirm" element={<SshKeyConfirmPage />} />
        <Route path="/login" element={<p>sign-in page</p>} />
      </Routes>
      <HashProbe />
    </MemoryRouter>,
  );
}

const signIn = () => useAuthStore.setState({ isAuthenticated: true });

describe('SshKeyConfirmPage', () => {
  beforeEach(() => { vi.resetAllMocks(); sessionStorage.clear(); feature.on = true; useAuthStore.setState({ isAuthenticated: false }); });

  test('adds the key only when the person presses the button, and drops the token from the address', async () => {
    signIn();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { name: 'laptop', fingerprint: 'SHA256:abc' } } as never);
    const u = userEvent.setup();
    open('#token=tok-1');
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByTestId('hash')).toBeEmptyDOMElement();
    await u.click(screen.getByRole('button', { name: 'Yes, add this key' }));
    expect(api.post).toHaveBeenCalledWith('/auth/ssh-keys/confirm', { token: 'tok-1' });
    expect(await screen.findByTestId('ssh-key-confirmed')).toHaveTextContent('laptop');
  });

  test('signed out, keeps the token for one sign-in and comes back', async () => {
    open('#token=tok-2');
    expect(await screen.findByText('sign-in page')).toBeInTheDocument();
    expect(afterSignInPath()).toBe('/account/ssh-keys/confirm');
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a used or old link says so', async () => {
    signIn();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 400, data: { error: 'cannot add this key' } } });
    const u = userEvent.setup();
    open('#token=tok-3');
    await u.click(screen.getByRole('button', { name: 'Yes, add this key' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/works once, for 30 minutes/);
    expect(afterSignInPath()).toBe('/');
  });

  test('with the bastion off it is an unknown page', () => {
    signIn();
    feature.on = false;
    open('#token=tok-4');
    expect(screen.getByRole('heading', { name: 'Page not found' })).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });
});

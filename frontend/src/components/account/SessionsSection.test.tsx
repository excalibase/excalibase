import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SessionsSection } from './SessionsSection';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const CURRENT = { id: 'aaaaaaaa-0000-4000-8000-000000000001', method: 'two-step', network: '203.0.113.0/24', agent: 'Firefox on Linux', createdAt: '2026-12-12T08:00:00Z', lastUsed: '2026-12-12T09:00:00Z', current: true };
const OTHER = { id: 'aaaaaaaa-0000-4000-8000-000000000002', method: 'oauth-github', network: '198.51.100.0/24', agent: 'Chrome on macOS', createdAt: '2026-12-11T08:00:00Z', current: false };
const OLD = { id: 'aaaaaaaa-0000-4000-8000-000000000003', method: 'login', createdAt: '2026-12-11T07:00:00Z', current: false };

function renderSection(sessions = [CURRENT, OTHER, OLD]) {
  vi.mocked(api.get).mockResolvedValue({ data: { sessions } } as never);
  return render(<SessionsSection />);
}

describe('SessionsSection', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists every session and marks this browser, which has no sign-out button', async () => {
    renderSection();
    const current = await screen.findByTestId(`session-${CURRENT.id}`);
    expect(api.get).toHaveBeenCalledWith('/auth/sessions/');
    expect(current).toHaveTextContent('Firefox on Linux');
    expect(current).toHaveTextContent('This browser');
    expect(current).toHaveTextContent('203.0.113.0/24');
    expect(within(current).queryByRole('button', { name: /sign out/i })).not.toBeInTheDocument();
    const other = screen.getByTestId(`session-${OTHER.id}`);
    expect(other).toHaveTextContent('GitHub');
    expect(within(other).getByRole('button', { name: 'Sign out' })).toBeEnabled();
    expect(screen.getByTestId(`session-${OLD.id}`)).toHaveTextContent('Unknown browser');
  });

  test('names the page of the keys as the menu does', async () => {
    renderSection();
    await screen.findByTestId(`session-${CURRENT.id}`);
    expect(screen.getByText(/manage them on the Access keys page/)).toBeInTheDocument();
  });

  test('signing out one session ends only that one', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockResolvedValue({ data: { status: 'ended' } } as never);
    renderSection();
    const other = await screen.findByTestId(`session-${OTHER.id}`);
    await u.click(within(other).getByRole('button', { name: 'Sign out' }));
    await waitFor(() => expect(screen.queryByTestId(`session-${OTHER.id}`)).not.toBeInTheDocument());
    expect(api.delete).toHaveBeenCalledWith(`/auth/sessions/${OTHER.id}`);
    expect(screen.getByTestId(`session-${CURRENT.id}`)).toBeInTheDocument();
    expect(screen.getByTestId(`session-${OLD.id}`)).toBeInTheDocument();
  });

  test('sign out everywhere else keeps only this browser', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { ended: 2 } } as never);
    renderSection();
    await u.click(await screen.findByRole('button', { name: 'Sign out everywhere else' }));
    await waitFor(() => expect(screen.queryByTestId(`session-${OTHER.id}`)).not.toBeInTheDocument());
    expect(api.post).toHaveBeenCalledWith('/auth/sessions/revoke-others');
    expect(screen.queryByTestId(`session-${OLD.id}`)).not.toBeInTheDocument();
    expect(screen.getByTestId(`session-${CURRENT.id}`)).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('Signed out 2 other sessions');
  });

  test('with only this browser signed in there is nothing else to sign out of', async () => {
    renderSection([CURRENT]);
    expect(await screen.findByTestId(`session-${CURRENT.id}`)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Sign out everywhere else' })).toBeDisabled();
  });

  test('a refused sign-out says why and keeps the row', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 404, data: { error: 'session not found' } } });
    renderSection();
    const other = await screen.findByTestId(`session-${OTHER.id}`);
    await u.click(within(other).getByRole('button', { name: 'Sign out' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('session not found');
    expect(screen.getByTestId(`session-${OTHER.id}`)).toBeInTheDocument();
  });

  test('says so when the list cannot be read', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('down'));
    render(<SessionsSection />);
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not read your sessions');
  });
});

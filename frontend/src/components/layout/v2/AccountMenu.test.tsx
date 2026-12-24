import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccountMenu } from './TopBar';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const EMAIL = 'a.very.long.address@department.example.com';

async function open(customerPages: boolean) {
  useAuthStore.setState({ user: { id: 'u1', username: 'mai', email: EMAIL, role: 'user' }, isAuthenticated: true });
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', supportEmail: 'help@example.test' } } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter><AccountMenu customerPages={customerPages} /></MemoryRouter>
    </QueryClientProvider>,
  );
  await vi.waitFor(() => expect(client.getQueryData(['config'])).toBeDefined());
  await userEvent.click(screen.getByRole('button', { name: 'Account menu' }));
  return screen.getByRole('menu');
}

const follows = (a: Node, b: Node) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);

describe('account menu', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the button is a round initial and still names the person', async () => {
    await open(true);
    const button = screen.getByRole('button', { name: 'Account menu' });
    expect(screen.getByTestId('account-initial')).toHaveTextContent('M');
    expect(button).toHaveTextContent('mai');
  });

  test('the top of the menu has the name and the full address together', async () => {
    const menu = await open(true);
    const who = screen.getByTestId('account-who');
    expect(who).toHaveTextContent('mai');
    expect(who).toHaveTextContent(EMAIL);
    expect(screen.getByText(EMAIL)).toHaveAttribute('title', EMAIL);
    expect(follows(who, screen.getByRole('menuitem', { name: 'Account' }))).toBe(true);
    expect(menu).toContainElement(who);
  });

  test('a line stands before Sign out', async () => {
    await open(true);
    const lines = screen.getAllByRole('separator');
    const last = lines[lines.length - 1];
    expect(follows(screen.getByRole('menuitem', { name: /theme/i }), last)).toBe(true);
    expect(follows(last, screen.getByRole('menuitem', { name: 'Sign out' }))).toBe(true);
  });

  test('customers get Contact support, the staff console does not', async () => {
    await open(true);
    expect(screen.getByRole('menuitem', { name: 'Contact support' })).toBeInTheDocument();
  });

  test('the staff console menu has no Contact support', async () => {
    await open(false);
    expect(screen.getByRole('menuitem', { name: 'Sign out' })).toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Contact support' })).toBeNull();
  });
});

import { describe, test, expect, vi, beforeEach } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { GrantCreditDialog } from './GrantCreditDialog';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const setup = () => {
  const onDone = vi.fn();
  render(<QueryClientProvider client={new QueryClient()}><GrantCreditDialog orgId="org-9" orgSlug="acme" onDone={onDone} onCancel={vi.fn()} /></QueryClientProvider>);
  return onDone;
};
const fill = async (amount: string, reason: string, code = '123456') => {
  await userEvent.type(screen.getByLabelText('Amount in dollars'), amount);
  await userEvent.type(screen.getByLabelText('Reason'), reason);
  if (code) await userEvent.type(screen.getByLabelText('Two-step code'), code);
};

// A half typed date as Chrome, Firefox and Safari report it: no value, no change event, only this mark.
const halfType = (field: HTMLElement, half: boolean) => {
  Object.defineProperty(field, 'validity', { configurable: true, value: { badInput: half } });
  fireEvent.keyUp(field);
};

beforeEach(() => vi.clearAllMocks());

describe('Grant credit dialog', () => {
  test('sends micros, the reason and an idempotency key', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: {} });
    const onDone = setup();
    await fill('25.5', 'goodwill after the outage');
    await userEvent.click(screen.getByRole('button', { name: 'Add credit' }));
    await waitFor(() => expect(onDone).toHaveBeenCalled());
    const [url, body, config] = vi.mocked(api.post).mock.calls[0];
    expect(url).toBe('/admin/console/orgs/org-9/credits');
    expect(body).toMatchObject({ amountMicros: 25_500_000, reason: 'goodwill after the outage', stepUpCode: '123456' });
    expect((config as { headers: Record<string, string> }).headers['Idempotency-Key']).toMatch(/^grant-/);
  });

  test('taking credit back sends a negative amount', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: {} });
    setup();
    await userEvent.selectOptions(screen.getByLabelText('Action'), 'take');
    await fill('10', 'claw back after a refund');
    await userEvent.click(screen.getByRole('button', { name: 'Take back credit' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ amountMicros: -10_000_000 });
  });

  test('refuses a bad amount and one above the cap before asking the server', async () => {
    setup();
    await fill('abc', 'a reason that is long enough');
    expect(screen.getByRole('alert')).toHaveTextContent(/Enter an amount/);
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();
    await userEvent.clear(screen.getByLabelText('Amount in dollars'));
    await userEvent.type(screen.getByLabelText('Amount in dollars'), '1000.01');
    expect(screen.getByRole('alert')).toHaveTextContent(/at most \$1,000.00/);
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a year that is too long is said beside the field, and nothing is sent until it is right', async () => {
    setup();
    await fill('5', 'goodwill after the outage');
    const expiry = screen.getByLabelText('Expires on (UTC, optional)');
    fireEvent.change(expiry, { target: { value: '202612-12-04' } });
    fireEvent.blur(expiry);
    expect(screen.getByRole('alert')).toHaveTextContent('This is not a complete date: fill in every part, and write the year with four digits.');
    expect(expiry).toHaveValue('202612-12-04');
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();

    fireEvent.change(expiry, { target: { value: '2026-12-04' } });
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Amount in dollars')).toHaveValue('5');
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeEnabled();
  });

  test('a half typed expiry never means credit without one', async () => {
    setup();
    await fill('5', 'goodwill after the outage');
    const expiry = screen.getByLabelText('Expires on (UTC, optional)');
    halfType(expiry, true);
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();
    fireEvent.blur(expiry);
    expect(screen.getByRole('alert')).toHaveTextContent(/not a complete date/);
    expect(expiry).toHaveAccessibleDescription(/not a complete date/);
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();

    await userEvent.selectOptions(screen.getByLabelText('Action'), 'take');
    expect(screen.getByRole('button', { name: 'Take back credit' })).toBeEnabled();
  });

  test('without a full two-step code nothing can be sent', async () => {
    setup();
    await fill('5', 'goodwill after the outage', '');
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Two-step code'), '12345');
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Two-step code'), '6');
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeEnabled();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a refused code shows the server reason and keeps the dialog open', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 403, data: { error: 'a current two-step code is required' } } });
    const onDone = setup();
    await fill('5', 'goodwill after the outage');
    await userEvent.click(screen.getByRole('button', { name: 'Add credit' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('a current two-step code is required');
    expect(onDone).not.toHaveBeenCalled();
  });

  test('a short reason keeps the button off', async () => {
    setup();
    await fill('5', 'short');
    expect(screen.getByRole('button', { name: 'Add credit' })).toBeDisabled();
  });
});

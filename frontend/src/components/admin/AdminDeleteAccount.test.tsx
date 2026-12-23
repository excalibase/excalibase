import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../api/client';
import { AdminDeleteAccount, AdminDeleteOutcomeNotice, type AdminDeleteOutcome } from './AdminDeleteAccount';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), delete: vi.fn() } }));

const TARGET = { id: 'u-1', email: 'dev1@acme.test' };

function renderFlow() {
  const onFinished = vi.fn<(outcome: AdminDeleteOutcome) => void>();
  const onCancel = vi.fn();
  render(<AdminDeleteAccount target={TARGET} onFinished={onFinished} onCancel={onCancel} />);
  return { onFinished, onCancel };
}

async function confirmDelete() {
  const dialog = screen.getByRole('dialog');
  const button = within(dialog).getByRole('button', { name: 'Delete account' });
  expect(button).toBeDisabled();
  await userEvent.type(within(dialog).getByRole('textbox'), TARGET.email);
  await userEvent.click(button);
}

function renderNotice(outcome: AdminDeleteOutcome) {
  render(<AdminDeleteOutcomeNotice outcome={outcome} onDismiss={() => undefined} />);
  return screen.getByTestId('admin-delete-outcome');
}

describe('AdminDeleteAccount', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the address must be typed, then a finished delete is reported as deleted', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 200, data: { status: 'deleted' } } as never);
    const { onFinished } = renderFlow();
    await confirmDelete();
    expect(api.delete).toHaveBeenCalledWith('/auth/users/u-1');
    expect(onFinished).toHaveBeenCalledWith({ kind: 'deleted', email: TARGET.email });
  });

  test('a 202 is reported as pending', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { status: 'pending', detail: 'projects first' } } as never);
    const { onFinished } = renderFlow();
    await confirmDelete();
    expect(onFinished).toHaveBeenCalledWith({ kind: 'pending', email: TARGET.email });
  });

  test('a 409 for shared orgs carries the orgs', async () => {
    const orgs = [{ id: 'o1', name: 'Acme', otherMembers: 2 }];
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'transfer ownership of your shared organizations first', orgs } } });
    const { onFinished } = renderFlow();
    await confirmDelete();
    expect(onFinished).toHaveBeenCalledWith({ kind: 'shared', email: TARGET.email, orgs });
  });

  test('any other refusal carries its reason and the projects it names', async () => {
    const projects = [{ id: 'p-9', name: 'billing-db', orgId: 'o1', status: 'ACTIVE', deletionProtection: true }];
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'turn deletion protection off on these projects first', projects } } });
    const { onFinished } = renderFlow();
    await confirmDelete();
    expect(onFinished).toHaveBeenCalledWith({ kind: 'refused', email: TARGET.email, message: 'turn deletion protection off on these projects first', projects: ['billing-db'] });
  });

  test('for a suspended account the confirmation says the address can sign up again', () => {
    render(<AdminDeleteAccount target={{ ...TARGET, status: 'suspended' }} onFinished={vi.fn()} onCancel={vi.fn()} />);
    expect(screen.getByRole('dialog')).toHaveTextContent('this address can then sign up again');
  });

  test('for any other account it says nothing about signing up', () => {
    render(<AdminDeleteAccount target={{ ...TARGET, status: 'active' }} onFinished={vi.fn()} onCancel={vi.fn()} />);
    expect(screen.getByRole('dialog')).not.toHaveTextContent('sign up again');
  });

  test('cancel leaves without a call', async () => {
    const { onCancel } = renderFlow();
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    expect(onCancel).toHaveBeenCalled();
    expect(api.delete).not.toHaveBeenCalled();
  });
});

describe('AdminDeleteOutcomeNotice', () => {
  test('deleted', () => {
    expect(renderNotice({ kind: 'deleted', email: TARGET.email })).toHaveTextContent(`${TARGET.email} was deleted.`);
  });

  test('pending says the account is off and what it waits for', () => {
    const notice = renderNotice({ kind: 'pending', email: TARGET.email });
    expect(notice).toHaveTextContent(/switched off/);
    expect(notice).toHaveTextContent(/projects of the organizations it owned alone/);
  });

  test('shared orgs are named with their members, and the way forward is said', () => {
    const notice = renderNotice({ kind: 'shared', email: TARGET.email, orgs: [{ id: 'o1', name: 'Acme', otherMembers: 2 }] });
    expect(notice).toHaveTextContent('Acme (2 other members)');
    expect(notice).toHaveTextContent(/another Owner/);
    expect(notice).not.toHaveTextContent(/your shared/);
  });

  test('one other member is said in the singular', () => {
    const notice = renderNotice({ kind: 'shared', email: TARGET.email, orgs: [{ id: 'o1', name: 'Acme', otherMembers: 1 }] });
    expect(notice).toHaveTextContent('Acme (1 other member)');
  });

  test('a refusal shows the reason and the projects', () => {
    const notice = renderNotice({ kind: 'refused', email: TARGET.email, message: 'this is the last platform admin', projects: ['billing-db'] });
    expect(notice).toHaveTextContent('this is the last platform admin');
    expect(notice).toHaveTextContent('billing-db');
    expect(notice).toHaveAttribute('role', 'alert');
  });
});

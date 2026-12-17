import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { BulkConfirmDialog } from './BulkConfirmDialog';

HTMLDialogElement.prototype.showModal = HTMLDialogElement.prototype.showModal ?? function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
HTMLDialogElement.prototype.close = HTMLDialogElement.prototype.close ?? function close(this: HTMLDialogElement) { this.removeAttribute('open'); };

const setup = (props: Partial<React.ComponentProps<typeof BulkConfirmDialog>> = {}) => {
  const onConfirm = vi.fn();
  const onCancel = vi.fn();
  render(<BulkConfirmDialog count={123} amountText="$100.00" campaign="dec-2026-goodwill" busy={false} onConfirm={onConfirm} onCancel={onCancel} {...props} />);
  return { onConfirm, onCancel };
};

describe('Bulk grant confirm dialog', () => {
  test('says what is about to happen and asks for the count', () => {
    setup();
    expect(screen.getByText(/Grant \$100.00 to 123 organizations/)).toBeInTheDocument();
    expect(screen.getByText(/waits and lands when they accept/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Grant credit' })).toBeDisabled();
  });

  test('stays off until the exact count and a full two-step code are typed', async () => {
    const { onConfirm } = setup();
    const grant = screen.getByRole('button', { name: 'Grant credit' });
    await userEvent.type(screen.getByLabelText(/to confirm/), '122');
    await userEvent.type(screen.getByLabelText('Two-step code'), '123456');
    expect(grant).toBeDisabled();
    await userEvent.clear(screen.getByLabelText(/to confirm/));
    await userEvent.type(screen.getByLabelText(/to confirm/), '123');
    expect(grant).toBeEnabled();
    await userEvent.clear(screen.getByLabelText('Two-step code'));
    await userEvent.type(screen.getByLabelText('Two-step code'), '12345');
    expect(grant).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Two-step code'), '6');
    await userEvent.click(grant);
    expect(onConfirm).toHaveBeenCalledWith('123456');
  });

  test('the code takes digits only', async () => {
    setup();
    await userEvent.type(screen.getByLabelText('Two-step code'), '12ab34');
    expect(screen.getByLabelText('Two-step code')).toHaveValue('1234');
  });

  test('a running grant cannot be confirmed again or cancelled, and an error is shown', async () => {
    const { onCancel } = setup({ busy: true, error: 'a current two-step code is required' });
    expect(screen.getByRole('alert')).toHaveTextContent('a current two-step code is required');
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled();
    expect(onCancel).not.toHaveBeenCalled();
  });
});

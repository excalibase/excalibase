import { describe, expect, test, vi } from 'vitest';
import { cleanup as cleanupRender, fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TypedConfirmDialog } from './TypedConfirmDialog';

function renderDialog(props: Partial<React.ComponentProps<typeof TypedConfirmDialog>> = {}) {
  const onConfirm = vi.fn();
  const onCancel = vi.fn();
  render(<TypedConfirmDialog title="Retire the key" description="It stops verifying." word="retire" confirmLabel="Retire"
    onConfirm={onConfirm} onCancel={onCancel} {...props} />);
  return { onConfirm, onCancel };
}

describe('the typed confirmation dialog', () => {
  test('is a dialog named by its title', () => {
    renderDialog();
    expect(screen.getByRole('dialog', { name: 'Retire the key' })).toBeInTheDocument();
  });

  test('confirms only once the exact word is typed', async () => {
    const user = userEvent.setup();
    const { onConfirm } = renderDialog();
    const confirm = screen.getByRole('button', { name: 'Retire' });
    expect(confirm).toBeDisabled();
    await user.type(screen.getByLabelText(/to confirm/i), 'retire');
    expect(confirm).toBeEnabled();
    await user.click(confirm);
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  test('a near miss stays disabled: another case, a trailing space, a prefix', async () => {
    const user = userEvent.setup();
    renderDialog();
    const confirm = screen.getByRole('button', { name: 'Retire' });
    const field = screen.getByLabelText(/to confirm/i);
    for (const attempt of ['Retire', 'retire ', 'retir', 'retire retire']) {
      await user.clear(field);
      await user.type(field, attempt);
      expect(confirm).toBeDisabled();
    }
  });

  test('while busy neither button works, even with the word typed', async () => {
    const user = userEvent.setup();
    const { rerender } = render(<TypedConfirmDialog title="t" description="d" word="go" confirmLabel="Go" busy={false} onConfirm={() => {}} onCancel={() => {}} />);
    await user.type(screen.getByLabelText(/to confirm/i), 'go');
    expect(screen.getByRole('button', { name: 'Go' })).toBeEnabled();
    rerender(<TypedConfirmDialog title="t" description="d" word="go" confirmLabel="Go" busy onConfirm={() => {}} onCancel={() => {}} />);
    expect(screen.getByRole('button', { name: 'Go' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled();
  });

  test('Cancel calls onCancel and confirms nothing', async () => {
    const user = userEvent.setup();
    const { onConfirm, onCancel } = renderDialog();
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  test('opens as a modal dialog with focus in the field', () => {
    const showModal = vi.spyOn(HTMLDialogElement.prototype, 'showModal');
    renderDialog();
    expect(showModal).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText(/to confirm/i)).toHaveFocus();
    showModal.mockRestore();
  });

  test('Escape closes it through onCancel', () => {
    const { onCancel, onConfirm } = renderDialog();
    const cancelled = fireEvent(screen.getByRole('dialog'), new Event('cancel', { cancelable: true }));
    expect(cancelled).toBe(false);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  test('Escape while busy does nothing, and the browser is told not to close it', () => {
    const { onCancel } = renderDialog({ busy: true });
    const cancelled = fireEvent(screen.getByRole('dialog'), new Event('cancel', { cancelable: true }));
    expect(cancelled).toBe(false);
    expect(onCancel).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveAttribute('open');
  });

  test('closes the dialog element when it goes away', () => {
    const close = vi.spyOn(HTMLDialogElement.prototype, 'close');
    renderDialog();
    screen.getByRole('dialog');
    cleanupRender();
    expect(close).toHaveBeenCalled();
    close.mockRestore();
  });

  test('a second Escape that closes it natively reopens it while busy, and leaves through onCancel otherwise', () => {
    const busy = renderDialog({ busy: true });
    const dialog = screen.getByRole('dialog');
    dialog.removeAttribute('open');
    const showModal = vi.spyOn(HTMLDialogElement.prototype, 'showModal');
    fireEvent(dialog, new Event('close'));
    expect(showModal).toHaveBeenCalledTimes(1);
    expect(dialog).toHaveAttribute('open');
    expect(busy.onCancel).not.toHaveBeenCalled();
    cleanupRender();
    showModal.mockRestore();

    const idle = renderDialog();
    const closedDialog = screen.getByRole('dialog');
    closedDialog.removeAttribute('open');
    fireEvent(closedDialog, new Event('close'));
    expect(idle.onCancel).toHaveBeenCalledTimes(1);
  });

  test('a late close event while the dialog is open again is not the user leaving', () => {
    const { onCancel } = renderDialog();
    expect(screen.getByRole('dialog')).toHaveAttribute('open');
    fireEvent(screen.getByRole('dialog'), new Event('close'));
    expect(onCancel).not.toHaveBeenCalled();
  });

  test('does not open a dialog that is already open', () => {
    const showModal = vi.spyOn(HTMLDialogElement.prototype, 'showModal');
    renderDialog();
    expect(showModal).toHaveBeenCalledTimes(1);
    showModal.mockRestore();
  });
});

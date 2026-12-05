import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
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
  test('is a modal dialog named by its title', () => {
    renderDialog();
    expect(screen.getByRole('dialog', { name: 'Retire the key' })).toHaveAttribute('aria-modal', 'true');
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
});

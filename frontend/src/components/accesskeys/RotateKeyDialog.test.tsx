import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RotateKeyDialog } from './RotateKeyDialog';

const key = { id: 'EXCKA', accessKeyId: 'EXCKA', tokenPrefix: 'EXCKA', name: 'ci', scopes: 'read' };

describe('RotateKeyDialog', () => {
  test('stops the old key now unless a grace is chosen', async () => {
    const u = userEvent.setup();
    const onConfirm = vi.fn();
    render(<RotateKeyDialog token={key} loading={false} onClose={vi.fn()} onConfirm={onConfirm} />);
    expect(screen.getByRole('radio', { name: /stop the old key now/i })).toBeChecked();
    await u.click(screen.getByTestId('modal-confirm'));
    expect(onConfirm).toHaveBeenCalledWith(0);
  });

  test('is closed with no key', () => {
    render(<RotateKeyDialog token={null} loading={false} onClose={vi.fn()} onConfirm={vi.fn()} />);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ExpireKeyDialog } from './ExpireKeyDialog';

const key = { id: 'EXCKA', accessKeyId: 'EXCKA', tokenPrefix: 'EXCKA', name: 'ci', scopes: 'read', expiresAt: '2099-01-01T00:00:00Z' };

describe('ExpireKeyDialog', () => {
  test('expires the key now unless a later moment is chosen', async () => {
    const u = userEvent.setup();
    const onConfirm = vi.fn();
    render(<ExpireKeyDialog token={key} loading={false} onClose={vi.fn()} onConfirm={onConfirm} />);
    expect(screen.getByRole('radio', { name: 'Expire now' })).toBeChecked();
    expect(screen.getByTestId('modal-confirm')).toHaveTextContent('Expire now');
    await u.click(screen.getByTestId('modal-confirm'));
    expect(onConfirm).toHaveBeenCalledWith(1);
  });

  test('a chosen moment is sent in seconds and the button says Set expiry', async () => {
    const u = userEvent.setup();
    const onConfirm = vi.fn();
    render(<ExpireKeyDialog token={key} loading={false} onClose={vi.fn()} onConfirm={onConfirm} />);
    await u.click(screen.getByRole('radio', { name: 'In 1 hour' }));
    expect(screen.getByTestId('modal-confirm')).toHaveTextContent('Set expiry');
    await u.click(screen.getByTestId('modal-confirm'));
    expect(onConfirm).toHaveBeenCalledWith(3600);
  });

  test('a moment at or after the key\'s own end is disabled, since the end is never moved later', () => {
    const soon = { ...key, expiresAt: new Date(Date.now() + 2 * 3600 * 1000).toISOString() };
    render(<ExpireKeyDialog token={soon} loading={false} onClose={vi.fn()} onConfirm={vi.fn()} />);
    expect(screen.getByRole('radio', { name: 'In 1 hour' })).toBeEnabled();
    expect(screen.getByRole('radio', { name: 'In 24 hours' })).toBeDisabled();
  });

  test('is closed with no key', () => {
    render(<ExpireKeyDialog token={null} loading={false} onClose={vi.fn()} onConfirm={vi.fn()} />);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

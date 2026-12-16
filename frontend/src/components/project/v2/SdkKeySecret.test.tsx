import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SdkKeySecret } from './SdkKeySecret';
import type { CreatedSdkKey } from '../../../api/sdkKeys';

const key = (keyType: 'publishable' | 'secret'): CreatedSdkKey => ({ id: 1, keyPrefix: 'abc', keyType, name: 'ci', createdAt: '2026-10-01T00:00:00Z', plaintext: 'esk_x_PLAIN' });

describe('SdkKeySecret', () => {
  test('copies the key and says so', async () => {
    const write = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true });
    render(<SdkKeySecret created={key('publishable')} onDone={() => undefined} />);
    await userEvent.click(screen.getByRole('button', { name: 'Copy key' }));
    expect(write).toHaveBeenCalledWith('esk_x_PLAIN');
    expect(await screen.findByText('Key copied to the clipboard.')).toBeInTheDocument();
    expect(screen.queryByText(/Server only/)).not.toBeInTheDocument();
  });

  test('a refused clipboard says to copy by hand; the key stays on screen', async () => {
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockRejectedValue(new Error('denied')) }, configurable: true });
    render(<SdkKeySecret created={key('secret')} onDone={() => undefined} />);
    await userEvent.click(screen.getByRole('button', { name: 'Copy key' }));
    expect(await screen.findByText(/copy it by hand/)).toBeInTheDocument();
    expect(screen.getByLabelText('New key')).toHaveValue('esk_x_PLAIN');
    expect(screen.getByText(/Server only/)).toBeInTheDocument();
  });

  test('only "I have saved it" ends it', async () => {
    const done = vi.fn();
    render(<SdkKeySecret created={key('publishable')} onDone={done} />);
    await userEvent.keyboard('{Escape}');
    expect(done).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole('button', { name: 'I have saved it' }));
    expect(done).toHaveBeenCalledTimes(1);
  });
});

import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { DisableTwoStep } from './DisableTwoStep';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { post: vi.fn(), delete: vi.fn(), get: vi.fn() } }));

beforeEach(() => vi.clearAllMocks());

describe('DisableTwoStep', () => {
  test('turning off needs a code and sends the code as typed', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    const done = vi.fn();
    render(<DisableTwoStep onDisabled={done} />);
    expect(screen.getByRole('button', { name: 'Turn off' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Code from the app'), '123456');
    await userEvent.click(screen.getByRole('button', { name: 'Turn off' }));
    await waitFor(() => expect(done).toHaveBeenCalledOnce());
    expect(api.post).toHaveBeenCalledWith('/auth/mfa/disable', { code: '123456' });
  });

  test('a recovery code can be used instead, and a refusal keeps it on', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 401, data: { error: 'that code was not accepted' } } });
    const done = vi.fn();
    render(<DisableTwoStep onDisabled={done} />);
    await userEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await userEvent.type(screen.getByLabelText('Recovery code'), 'AAAAA-BBBBB');
    await userEvent.click(screen.getByRole('button', { name: 'Turn off' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('that code was not accepted');
    expect(api.post).toHaveBeenCalledWith('/auth/mfa/disable', { recoveryCode: 'AAAAA-BBBBB' });
    expect(done).not.toHaveBeenCalled();
  });
});

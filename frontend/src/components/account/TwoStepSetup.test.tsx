import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Enroll, RecoveryCodes } from './TwoStepSetup';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

describe('TwoStepSetup', () => {
  test('recovery codes say why they are shown and wait for the person to save them', async () => {
    const onDone = vi.fn();
    render(<RecoveryCodes codes={['AAAAA-BBBBB']} intro="Your old codes no longer work." onDone={onDone} />);
    expect(screen.getByTestId('recovery-codes')).toHaveTextContent('Your old codes no longer work.');
    expect(screen.getByTestId('recovery-codes')).toHaveTextContent('AAAAA-BBBBB');
    await userEvent.setup().click(screen.getByRole('button', { name: 'I saved them' }));
    expect(onDone).toHaveBeenCalledOnce();
  });

  test('set-up waits for the password', () => {
    render(<Enroll onConfirmed={vi.fn()} />);
    expect(screen.getByRole('button', { name: 'Set up two-step sign-in' })).toBeDisabled();
  });
});

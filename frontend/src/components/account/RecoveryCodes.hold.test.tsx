import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RecoveryCodes } from './TwoStepSetup';
import { useHeldSecret } from '../../stores/held-secret';

beforeEach(() => useHeldSecret.setState({ holders: [] }));

describe('recovery codes are shown once, so the shell asks before leaving', () => {
  test('held while the codes are on screen and let go when they are saved', async () => {
    const done = vi.fn();
    const view = render(<RecoveryCodes codes={['AAAAA-BBBBB']} onDone={done} />);
    expect(useHeldSecret.getState().holders).toEqual(['recovery-codes']);
    await userEvent.click(screen.getByRole('button', { name: 'I saved them' }));
    expect(done).toHaveBeenCalledOnce();
    view.unmount();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });
});

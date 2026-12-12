import { describe, test, expect } from 'vitest';
import { useState } from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_REAUTH, ReauthFields, toProof, type ReauthValue } from './ReauthFields';

function Harness({ twoStepOn }: { readonly twoStepOn: boolean }) {
  const [value, setValue] = useState<ReauthValue>(EMPTY_REAUTH);
  return (
    <>
      <ReauthFields value={value} onChange={setValue} twoStepOn={twoStepOn} passwordHint="no password? leave it empty" />
      <output data-testid="proof">{JSON.stringify(toProof(value))}</output>
    </>
  );
}

describe('ReauthFields', () => {
  test('without two-step only the password is asked', () => {
    render(<Harness twoStepOn={false} />);
    expect(screen.getByLabelText('Your password')).toBeInTheDocument();
    expect(screen.getByText('no password? leave it empty')).toBeInTheDocument();
    expect(screen.queryByLabelText('Code from the app')).not.toBeInTheDocument();
  });

  test('the typed code goes as an app code or, after the switch, as a recovery code, never both', async () => {
    const u = userEvent.setup();
    render(<Harness twoStepOn />);
    await u.type(screen.getByLabelText('Your password'), 'pw');
    await u.type(screen.getByLabelText('Code from the app'), ' 123456 ');
    expect(JSON.parse(screen.getByTestId('proof').textContent ?? '')).toEqual({ password: 'pw', code: '123456' });

    await u.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    expect(screen.getByLabelText('Recovery code')).toHaveValue('');
    await u.type(screen.getByLabelText('Recovery code'), 'AAAAA-BBBBB');
    expect(JSON.parse(screen.getByTestId('proof').textContent ?? '')).toEqual({ password: 'pw', recoveryCode: 'AAAAA-BBBBB' });

    await u.click(screen.getByRole('button', { name: 'Use the app instead' }));
    expect(screen.getByLabelText('Code from the app')).toHaveValue('');
  });
});

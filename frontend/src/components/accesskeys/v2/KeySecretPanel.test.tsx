import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { KeySecretPanel } from './KeySecretPanel';
import { useHeldSecret } from '../../../stores/held-secret';
import * as csv from '../../../api/accessKeysCsv';
import type { IssuedKey } from '../../../api/accessKeys';

const SECRET = 'S3cretValue_abcdefghijklmnopqrstuvwxyz0123456';
const issued: IssuedKey = { keyId: 'EXCKNEW0001', secret: SECRET, bearer: `EXCKNEW0001.${SECRET}`, isLegacy: false, name: 'deploy', expiresAt: '2099-01-01T00:00:00Z' };

beforeEach(() => useHeldSecret.setState({ holders: [] }));

describe('KeySecretPanel', () => {
  test('shows the name, the policy and the bearer form, and holds the shell while it is on screen', () => {
    const view = render(<KeySecretPanel issued={issued} policy="deploy [shop]" onDone={() => {}} />);
    expect(screen.getByText(/Policy:/).parentElement).toHaveTextContent('deploy [shop]');
    expect(screen.getByText(/Authorization: Bearer EXCKNEW0001\.<secret>/)).toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual(['access-key-secret']);
    view.unmount();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('a legacy token has no key id in its bearer header', () => {
    render(<KeySecretPanel issued={{ ...issued, isLegacy: true }} onDone={() => {}} />);
    expect(screen.getByText(/Authorization: Bearer <secret>/)).toBeInTheDocument();
  });

  test('Download .csv hands the key to the browser as a file named for it', async () => {
    const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {});
    render(<KeySecretPanel issued={issued} onDone={() => {}} />);
    await userEvent.click(screen.getByRole('button', { name: 'Download .csv' }));
    expect(download).toHaveBeenCalledWith('excalibase-access-key-EXCKNEW0001.csv', expect.stringContaining(SECRET));
  });

  test('a refused clipboard says to copy by hand', async () => {
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockRejectedValue(new Error('no')) }, configurable: true });
    render(<KeySecretPanel issued={issued} onDone={() => {}} />);
    await userEvent.click(screen.getByRole('button', { name: 'Copy key id' }));
    expect(await screen.findByText(/select the text and copy it by hand/)).toBeInTheDocument();
  });
});

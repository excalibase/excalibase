import { describe, test, expect } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useState } from 'react';
import { OneTimePasswordPanel } from './OneTimePasswordPanel';
import type { ConnectAddress } from './ConnectionParts';

const PASSWORD = 'test-password-not-real';

function Harness({ address }: { readonly address: ConnectAddress }) {
  const [open, setOpen] = useState(true);
  return open ? (
    <OneTimePasswordPanel
      projectId="p-1" password={PASSWORD} address={address}
      database="appdb" user="app" sslmode="require" onDone={() => setOpen(false)}
    />
  ) : <p>saved</p>;
}

const PUBLIC: ConnectAddress = { kind: 'public', host: 'p-1.db.excalibase.io', port: 26257 };

function recordClipboard(): string[] {
  const written: string[] = [];
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: (text: string) => { written.push(text); return Promise.resolve(); } },
  });
  return written;
}

describe('OneTimePasswordPanel', () => {
  test('shows the connection details and the password with a one-time warning', () => {
    render(<Harness address={PUBLIC} />);
    expect(screen.getByTestId('otp-password')).toHaveTextContent(PASSWORD);
    expect(screen.getByTestId('otp-host')).toHaveTextContent('p-1.db.excalibase.io');
    expect(screen.getByTestId('otp-port')).toHaveTextContent('26257');
    expect(screen.getByTestId('otp-database')).toHaveTextContent('appdb');
    expect(screen.getByTestId('otp-user')).toHaveTextContent('app');
    expect(screen.getByTestId('otp-sslmode')).toHaveTextContent('require');
    expect(screen.getByText('Copy it now. It will not be shown again.')).toBeInTheDocument();
  });

  test('copies the password', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    const written = recordClipboard();
    await user.click(screen.getByRole('button', { name: /^copy/i }));
    expect(written).toEqual([PASSWORD]);
  });

  test('offers a CSV download with the header and the row', () => {
    render(<Harness address={PUBLIC} />);
    const link = screen.getByRole('link', { name: /download csv/i });
    expect(link).toHaveAttribute('download', 'p-1-database-credentials.csv');
    const csv = decodeURIComponent(link.getAttribute('href')!.split(',').slice(1).join(','));
    expect(csv).toBe(
      'host,port,database,user,password,sslmode\n"p1.db.excalibase.io","26257","appdb","app","test-password-not-real","require"\n'
        .replace('p1.', 'p-1.'),
    );
  });

  test('drops the password from the page once saved', async () => {
    const user = userEvent.setup();
    const { container } = render(<Harness address={PUBLIC} />);
    recordClipboard();
    await user.click(screen.getByRole('button', { name: 'Copy password' }));
    await user.click(screen.getByRole('button', { name: /i've saved it/i }));
    expect(screen.getByText('saved')).toBeInTheDocument();
    expect(container.innerHTML).not.toContain(PASSWORD);
    expect(document.body.innerHTML).not.toContain(encodeURIComponent(PASSWORD));
  });

  test('with no public endpoint the panel host says so', () => {
    render(<Harness address={{ kind: 'none' }} />);
    expect(screen.getByTestId('otp-host')).toHaveTextContent('Not reachable from the internet');
    const csv = decodeURIComponent(screen.getByRole('link', { name: /download csv/i }).getAttribute('href')!);
    expect(csv.split('\n')[1].startsWith('"Not reachable from the internet","",')).toBe(true);
  });

  test('with no public endpoint it says where the host and port are found later', () => {
    render(<Harness address={{ kind: 'none' }} />);
    expect(screen.getByTestId('otp-address-hint')).toHaveTextContent(/public access/i);
    expect(screen.getByTestId('otp-address-hint')).toHaveTextContent(/see Database, then Connect|under Database, then Connect/);
  });

  test('with a public endpoint there is no address hint', () => {
    render(<Harness address={PUBLIC} />);
    expect(screen.queryByTestId('otp-address-hint')).not.toBeInTheDocument();
  });

  test('a login still being created shows a reason, not a dash', () => {
    render(
      <OneTimePasswordPanel
        projectId="p-1" password={PASSWORD} address={PUBLIC} database="" user="" pending
        sslmode="require" onDone={() => undefined}
      />,
    );
    expect(screen.getByTestId('otp-user')).toHaveTextContent(/ready/i);
    expect(screen.getByTestId('otp-database')).toHaveTextContent(/ready/i);
    expect(screen.getByTestId('otp-user')).not.toHaveTextContent('—');
  });

  test('Download CSV is disabled while the login is pending, and the password stays usable', () => {
    render(
      <OneTimePasswordPanel
        projectId="p-1" password={PASSWORD} address={PUBLIC} database="" user="" pending
        sslmode="require" onDone={() => undefined}
      />,
    );
    expect(screen.getByRole('button', { name: /download csv/i })).toBeDisabled();
    expect(screen.queryByRole('link', { name: /download csv/i })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^copy/i })).toBeEnabled();
    expect(screen.getByRole('button', { name: /i've saved it/i })).toBeEnabled();
  });

  test('the CSV host cell says what the dialog says when there is no public endpoint', () => {
    render(<Harness address={{ kind: 'none' }} />);
    const csv = decodeURIComponent(screen.getByRole('link', { name: /download csv/i }).getAttribute('href')!);
    expect(csv.split('\n')[1].startsWith('"Not reachable from the internet","",')).toBe(true);
  });
});

describe('closing before the password was saved (EXC-1035 U4)', () => {
  const done = () => screen.getByRole('button', { name: "I've saved it" });

  test('asks first when the password was neither copied nor downloaded', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    await user.click(done());
    expect(screen.getByRole('dialog', { name: 'Close without a copy?' })).toBeInTheDocument();
    expect(screen.getByTestId('otp-password')).toHaveTextContent(PASSWORD);
    await user.click(screen.getByRole('button', { name: 'Close anyway' }));
    expect(screen.getByText('saved')).toBeInTheDocument();
  });

  test('keeps the password on screen when the person goes back', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    await user.click(done());
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByTestId('otp-password')).toHaveTextContent(PASSWORD);
  });

  test('closes at once after the copy button', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    recordClipboard();
    await user.click(screen.getByRole('button', { name: 'Copy password' }));
    await user.click(done());
    expect(screen.getByText('saved')).toBeInTheDocument();
  });

  test('closes at once after the password was copied by hand', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    fireEvent.copy(screen.getByTestId('otp-password'));
    await user.click(done());
    expect(screen.getByText('saved')).toBeInTheDocument();
  });

  test('closes at once after the CSV was downloaded', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    await user.click(screen.getByRole('link', { name: /download csv/i }));
    await user.click(done());
    expect(screen.getByText('saved')).toBeInTheDocument();
  });

  test('a copy button that fails does not count as a copy', async () => {
    const user = userEvent.setup();
    render(<Harness address={PUBLIC} />);
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: () => Promise.reject(new Error('blocked')) } });
    await user.click(screen.getByRole('button', { name: 'Copy password' }));
    await user.click(done());
    expect(screen.getByRole('dialog', { name: 'Close without a copy?' })).toBeInTheDocument();
  });
});

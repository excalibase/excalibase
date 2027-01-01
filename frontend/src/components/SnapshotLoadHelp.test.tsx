import { describe, expect, test } from 'vitest';
import { render, screen } from '@testing-library/react';
import { SnapshotLoadHelp } from './SnapshotLoadHelp';

describe('SnapshotLoadHelp (EXC-1334)', () => {
  test('one pg_restore command loads the file into a new project or an own Postgres', () => {
    render(<SnapshotLoadHelp />);
    expect(screen.getByText('pg_restore --no-owner --no-privileges -d "<connection string>" snapshot.dump')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Copy load command' })).toBeInTheDocument();
    const help = screen.getByTestId('snapshot-load-help');
    expect(help).toHaveTextContent('a new Excalibase project');
    expect(help).toHaveTextContent('a Postgres of your own');
  });

  test('says what the file does not hold and what the load does not apply', () => {
    render(<SnapshotLoadHelp />);
    const help = screen.getByTestId('snapshot-load-help');
    for (const lost of ['scheduled functions', 'cron jobs', 'realtime', 'grants', 'revokes']) expect(help).toHaveTextContent(lost);
    expect(help).toHaveTextContent('belong to your own login');
    expect(help).toHaveTextContent('access you took away with REVOKE is back after the load');
  });

  // The command's own words are run on a real older file by the server's load test.
  test('gives the command for an older file, and the one error that is harmless', () => {
    render(<SnapshotLoadHelp />);
    const command = screen.getByText(/^pg_restore -l snapshot\.dump \| grep -vE /);
    expect(command).toHaveTextContent('> load.list && pg_restore --no-owner --no-privileges -L load.list -d "<connection string>" snapshot.dump');
    expect(screen.getByRole('button', { name: 'Copy older file command' })).toBeInTheDocument();
    expect(screen.getByTestId('snapshot-load-help')).toHaveTextContent('An error that the schema extensions already exists is harmless');
    expect(screen.getByTestId('snapshot-load-help')).toHaveTextContent('their names together with their owner, postgres or cdc_watcher');
  });

  test('the older file command leaves out the platform\'s number table and keeps a customer\'s own of a like name', () => {
    render(<SnapshotLoadHelp />);
    const shown = screen.getByText(/^pg_restore -l snapshot\.dump \| grep -vE /).textContent ?? '';
    const leftOut = new RegExp(/grep -vE '([^']+)'/.exec(shown)?.[1] ?? 'no pattern in the command');
    for (const line of [
      '9; 2615 16500 SCHEMA - excalibase_claim postgres',
      '4312; 0 0 ACL - SCHEMA excalibase_claim postgres',
      '231; 1259 16501 TABLE excalibase_claim shown postgres',
      '4300; 0 16501 TABLE DATA excalibase_claim shown postgres',
      '4150; 2606 16505 CONSTRAINT excalibase_claim shown shown_pkey postgres',
    ]) expect(line).toMatch(leftOut);
    for (const line of [
      '232; 1259 16510 TABLE public excalibase_claim owner_app',
      '10; 2615 16520 SCHEMA - excalibase_claims owner_app',
      '11; 2615 16521 SCHEMA - excalibase_claim owner_app',
    ]) expect(line).not.toMatch(leftOut);
  });
});

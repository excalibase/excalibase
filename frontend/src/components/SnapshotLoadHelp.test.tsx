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
});

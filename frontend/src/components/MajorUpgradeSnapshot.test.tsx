import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MajorUpgradeSnapshot } from './MajorUpgradeSnapshot';

describe('MajorUpgradeSnapshot', () => {
  test('reports the tick and the version the file loads into', async () => {
    const onAcknowledge = vi.fn();
    render(
      <MajorUpgradeSnapshot projectId="p-9" currentName="PostgreSQL 15" disabled={false} acknowledged={false}
        onAcknowledge={onAcknowledge} />,
    );
    expect(screen.getByTestId('major-upgrade-snapshot')).toHaveTextContent('into a PostgreSQL 15 database');
    await userEvent.setup().click(screen.getByRole('checkbox'));
    expect(onAcknowledge).toHaveBeenCalledWith(true);
  });

  test('shows the command that loads the file (EXC-1334)', () => {
    render(<MajorUpgradeSnapshot projectId="p-9" currentName="PostgreSQL 15" disabled={false} acknowledged={false} onAcknowledge={vi.fn()} />);
    expect(screen.getByTestId('snapshot-load-help')).toHaveTextContent('pg_restore --no-owner --no-privileges');
  });
});

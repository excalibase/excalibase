import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { initialValues } from '../../../containers/appFormModel';
import { DiskSettings } from './DiskSettings';

const base = initialValues();

describe('DiskSettings', () => {
  test('ticking the box asks for a disk and, with several copies, for one copy', async () => {
    const onChange = vi.fn();
    render(<DiskSettings values={{ ...base, replicas: '3' }} errors={{}} disabled={false} onChange={onChange} />);
    await userEvent.click(screen.getByRole('checkbox', { name: 'Persistent disk' }));
    expect(onChange).toHaveBeenCalledWith({ diskEnabled: true, replicas: '1' });
  });

  test('with one copy only the disk is asked for', async () => {
    const onChange = vi.fn();
    render(<DiskSettings values={base} errors={{}} disabled={false} onChange={onChange} />);
    await userEvent.click(screen.getByRole('checkbox', { name: 'Persistent disk' }));
    expect(onChange).toHaveBeenCalledWith({ diskEnabled: true });
  });

  test('an attached disk cannot be unticked or moved here, and its errors show when new', () => {
    const { rerender } = render(<DiskSettings values={{ ...base, diskEnabled: true, diskAttached: true, diskSize: '2Gi' }} errors={{}} disabled={false} onChange={vi.fn()} />);
    expect(screen.getByRole('checkbox', { name: 'Persistent disk' })).toBeDisabled();
    expect(screen.getByLabelText('Mount path')).toBeDisabled();
    rerender(<DiskSettings values={{ ...base, diskEnabled: true }} errors={{ diskSize: 'The size must be a whole number of GiB, 1 or more.' }} disabled={false} onChange={vi.fn()} />);
    expect(screen.getByText(/whole number of GiB/)).toBeInTheDocument();
    expect(screen.getByLabelText('Mount path')).toBeEnabled();
  });

  test('says before the box is ticked that a disk has no backup (EXC-1326)', () => {
    render(<DiskSettings values={base} errors={{}} disabled={false} onChange={vi.fn()} />);
    expect(screen.getByText(/no backup and lives on one server: if that server is lost/)).toHaveTextContent('Keep a copy of important files in your database or file storage.');
  });

  test('a viewer cannot change anything', () => {
    render(<DiskSettings values={{ ...base, diskEnabled: true }} errors={{}} disabled onChange={vi.fn()} />);
    expect(screen.getByRole('checkbox', { name: 'Persistent disk' })).toBeDisabled();
    expect(screen.getByLabelText('Mount path')).toBeDisabled();
  });
});

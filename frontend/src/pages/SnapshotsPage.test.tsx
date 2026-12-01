import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SnapshotsPage } from './SnapshotsPage';
import { API_BASE } from '../api/base';

// EXC-906: a snapshot streams from the API as it is dumped; the page is a
// link to that export, with no stored list to load or delete.
vi.mock('../hooks/useRouteProjectId', () => ({ useRouteProjectId: () => 'p1' }));
vi.mock('../hooks/useDeploymentMode', () => ({ useStudioV2: () => ({ enabled: false, isLoading: false }) }));

const exportButton = () => screen.getByRole('button', { name: /Download snapshot/i });
const exportForm = () => exportButton().closest('form') as HTMLFormElement;
const fields = () => Array.from(new FormData(exportForm()).entries());

describe('SnapshotsPage', () => {
  // A form post always sends Origin, which the server requires for a cookie session.
  test('downloads by posting a form to the export route', () => {
    render(<SnapshotsPage />);
    expect(exportForm()).toHaveAttribute('method', 'post');
    expect(exportForm()).toHaveAttribute('action', `${API_BASE}/provision/p1/snapshot/export`);
    expect(exportForm()).not.toHaveAttribute('target');
    expect(fields()).toEqual([['format', 'custom']]);
  });

  test('the chosen format and scope go into the form, and the two only-choices exclude each other', async () => {
    render(<SnapshotsPage />);
    await userEvent.selectOptions(screen.getByLabelText('Format:'), 'plain');
    await userEvent.click(screen.getByLabelText('Schema only'));
    expect(fields()).toEqual([['format', 'plain'], ['schemaOnly', 'true']]);

    await userEvent.click(screen.getByLabelText('Data only'));
    expect(fields()).toEqual([['format', 'plain'], ['dataOnly', 'true']]);
    expect(screen.getByLabelText('Schema only')).not.toBeChecked();

    await userEvent.click(screen.getByLabelText('Schema only'));
    expect(screen.getByLabelText('Data only')).not.toBeChecked();
    expect(fields()).toEqual([['format', 'plain'], ['schemaOnly', 'true']]);
  });

  test('says the platform keeps no copy', () => {
    render(<SnapshotsPage />);
    expect(screen.getByText(/keeps no copy/i)).toBeInTheDocument();
  });
});

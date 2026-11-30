import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SnapshotsPage } from './SnapshotsPage';
import { API_BASE } from '../api/base';

// EXC-906: a snapshot streams from the API as it is dumped; the page is a
// link to that export, with no stored list to load or delete.
vi.mock('../hooks/useRouteProjectId', () => ({ useRouteProjectId: () => 'p1' }));

const exportLink = () => screen.getByRole('link', { name: /Download snapshot/i });

describe('SnapshotsPage', () => {
  test('downloads a full custom-format dump from the export route by default', () => {
    render(<SnapshotsPage />);
    expect(exportLink()).toHaveAttribute('href', `${API_BASE}/provision/p1/snapshot/export?format=custom`);
  });

  // The server accepts a cookie download only with a trusted Referer, so the link must send one.
  test('the link keeps the Referer the server checks', () => {
    render(<SnapshotsPage />);
    expect(exportLink().getAttribute('rel') ?? '').not.toMatch(/noreferrer/);
    expect(exportLink()).not.toHaveAttribute('referrerpolicy');
  });

  test('the chosen format and scope go into the link, and the two only-choices exclude each other', async () => {
    render(<SnapshotsPage />);
    await userEvent.selectOptions(screen.getByLabelText('Format:'), 'plain');
    await userEvent.click(screen.getByLabelText('Schema only'));
    expect(exportLink()).toHaveAttribute('href', `${API_BASE}/provision/p1/snapshot/export?format=plain&schemaOnly=true`);

    await userEvent.click(screen.getByLabelText('Data only'));
    expect(exportLink()).toHaveAttribute('href', `${API_BASE}/provision/p1/snapshot/export?format=plain&dataOnly=true`);
    expect(screen.getByLabelText('Schema only')).not.toBeChecked();

    await userEvent.click(screen.getByLabelText('Schema only'));
    expect(screen.getByLabelText('Data only')).not.toBeChecked();
    expect(exportLink()).toHaveAttribute('href', `${API_BASE}/provision/p1/snapshot/export?format=plain&schemaOnly=true`);
  });

  test('says the platform keeps no copy', () => {
    render(<SnapshotsPage />);
    expect(screen.getByText(/keeps no copy/i)).toBeInTheDocument();
  });
});

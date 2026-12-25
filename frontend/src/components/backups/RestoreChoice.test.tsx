import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RestoreForm } from './RestoreForm';
import { useProjectRoom } from './useProjectRoom';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('./useProjectRoom', () => ({ useProjectRoom: vi.fn() }));

function renderForm() {
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <RestoreForm projectId="p1" initialMode="in_place" />
    </QueryClientProvider>,
  );
}

// The owner's rule: the two ways to restore differ in downtime and cost, and both are said before the choice.
describe('the choice of where to restore', () => {
  beforeEach(() => vi.mocked(useProjectRoom).mockReturnValue({ full: false }));

  test('a full plan with several projects says so in the plural', () => {
    vi.mocked(useProjectRoom).mockReturnValue({ full: true, limit: 5 });
    renderForm();
    expect(screen.getByRole('radio', { name: /A new project/ })).toHaveAccessibleName(/Your plan allows 5 projects and they are in use:/);
  });

  test('says for each what it costs and what happens to the data, this project first and selected', () => {
    renderForm();

    const [first, second] = screen.getAllByRole('radio');
    expect(first).toBeChecked();
    expect(first).toHaveAccessibleName(/This project\s*Offline for a few minutes, no extra charge\. Your current data is replaced; the address and apps stay the same\./);
    expect(second).toHaveAccessibleName(/A new project\s*No downtime\. A new project with its own database, counted and charged like any other\. Move your app over, then delete the old one\./);
    expect(second).toHaveAccessibleName(/Changes made in the old database after the restore point are not in the new one\./);
    expect(second).toHaveAccessibleName(/Needs a free project on your plan\./);
  });

  test("a full plan is said in the server's words and number, and the server still decides", async () => {
    vi.mocked(useProjectRoom).mockReturnValue({ full: true, limit: 1 });
    renderForm();

    const second = screen.getByRole('radio', { name: /A new project/ });
    expect(second).toHaveAccessibleName(/Your plan allows 1 project and it is in use: restore into this project, delete one to free a slot, or move to a larger plan\./);
    expect(second).not.toHaveAccessibleName(/seems/);
    await userEvent.click(second);
    await userEvent.type(screen.getByLabelText(/New project name/i), 'copy');

    expect(screen.getByRole('button', { name: /Restore Latest Backup/i })).toBeEnabled();
  });

  test('says before a restore of this project what goes back in time and what stays revoked', async () => {
    renderForm();

    const note = screen.getByTestId('restore-goes-back');
    expect(note).toHaveTextContent('API keys made after the restore point are gone.');
    expect(note).toHaveTextContent('Everyone using your app signs in again, and users deleted or passwords changed since the restore point come back as they were.');
    expect(note).toHaveTextContent('Whether a user can sign in, and database logins you made with SQL, are as they were then too.');
    expect(note).toHaveTextContent('API keys you revoked stay revoked.');
    expect(note).toHaveTextContent('If you replaced a key since the restore point, make a new one after the restore.');

    await userEvent.click(screen.getByRole('radio', { name: /A new project/ }));
    expect(screen.queryByTestId('restore-goes-back')).toBeNull();
  });
});

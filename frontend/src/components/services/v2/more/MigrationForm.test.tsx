import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MigrationForm } from './MigrationForm';

const FORM = { version: 'V1', name: 'init', description: '', sql: 'select 1' };
const props = () => ({ form: FORM, held: null, refusal: null, busy: false, onChange: vi.fn(), onSubmit: vi.fn(), onCancel: vi.fn(), onRunAnyway: vi.fn(), onDismissAdvice: vi.fn() });

describe('MigrationForm', () => {
  test('submits when the version, name and SQL are there, and not otherwise', async () => {
    const p = props();
    const { rerender } = render(<MigrationForm {...p} />);
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    expect(p.onSubmit).toHaveBeenCalledTimes(1);
    rerender(<MigrationForm {...p} form={{ ...FORM, name: '' }} />);
    expect(screen.getByRole('button', { name: 'Review and apply' })).toBeDisabled();
    rerender(<MigrationForm {...p} busy />);
    expect(screen.getByRole('button', { name: 'Working…' })).toBeDisabled();
  });

  test('shows a refusal as an alert and reports edits', async () => {
    const p = props();
    render(<MigrationForm {...p} refusal="V1 is already applied." />);
    expect(screen.getByRole('alert')).toHaveTextContent('V1 is already applied.');
    await userEvent.type(screen.getByLabelText('Name'), 'x');
    expect(p.onChange).toHaveBeenCalledWith({ name: 'initx' });
  });
});

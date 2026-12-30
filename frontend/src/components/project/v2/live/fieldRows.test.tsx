import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { AddField, FieldRow } from './fieldRows';

describe('the rows of a field list', () => {
  test('a row changes only what was touched', async () => {
    const onChange = vi.fn();
    const field = { name: 'total', type: 'int', shown: true, sensitive: false } as const;
    render(<ul><FieldRow field={field} onChange={onChange} /></ul>);
    await userEvent.click(screen.getByRole('checkbox', { name: 'total' }));
    expect(onChange).toHaveBeenLastCalledWith({ ...field, shown: false });
    await userEvent.selectOptions(screen.getByLabelText('Type of total'), 'string');
    expect(onChange).toHaveBeenLastCalledWith({ ...field, type: 'string' });
    expect(screen.queryByText(/looks secret/)).not.toBeInTheDocument();
  });

  test('a field that looks secret says why it is not ticked', () => {
    render(<ul><FieldRow field={{ name: 'password', type: 'string', shown: false, sensitive: true }} onChange={vi.fn()} /></ul>);
    expect(screen.getByRole('checkbox')).not.toBeChecked();
    expect(screen.getByText(/looks secret/)).toBeInTheDocument();
  });

  test('a new field is added once and the box is empty again', async () => {
    const onAdd = vi.fn();
    render(<AddField taken={['total']} onAdd={onAdd} />);
    const box = screen.getByLabelText('New field');
    await userEvent.type(box, 'note');
    await userEvent.click(screen.getByRole('button', { name: 'Add field' }));
    expect(onAdd).toHaveBeenCalledExactlyOnceWith('note');
    expect(box).toHaveValue('');
    expect(screen.getByRole('button', { name: 'Add field' })).toBeDisabled();
  });

  test.each(['total', 'id', 'two words', '$where'])('the name %s cannot be added, and it says why', async (name) => {
    const onAdd = vi.fn();
    render(<AddField taken={['total']} onAdd={onAdd} />);
    await userEvent.type(screen.getByLabelText('New field'), name);
    expect(screen.getByRole('button', { name: 'Add field' })).toBeDisabled();
    expect(screen.getByText(/already listed are taken/)).toBeInTheDocument();
    expect(onAdd).not.toHaveBeenCalled();
  });
});

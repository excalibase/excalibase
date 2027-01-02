import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { VariableForm } from './VariableForm';
import { PORT_VARIABLE_NOTE } from '../../../containers/pipelineCopy';

const DB = [{ ref: 'main', label: 'main', mysql: false }];

describe('VariableForm', () => {
  test('a new variable is a secret by default and sends its draft', async () => {
    const onSubmit = vi.fn();
    render(<VariableForm busy={false} onSubmit={onSubmit} />);
    expect(screen.getByRole('checkbox', { name: /Secret/ })).toBeChecked();
    await userEvent.type(screen.getByLabelText('Name'), 'TOKEN_A');
    await userEvent.type(screen.getByLabelText('Value'), 'v1');
    await userEvent.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(onSubmit).toHaveBeenCalledWith({ name: 'TOKEN_A', kind: 'secret', value: 'v1' });
  });

  test('a name that holds a credential keeps the variable a secret and the box locked', async () => {
    render(<VariableForm busy={false} onSubmit={vi.fn()} />);
    await userEvent.click(screen.getByRole('checkbox', { name: /Secret/ }));
    expect(screen.getByLabelText('Value')).toHaveAttribute('type', 'text');
    await userEvent.type(screen.getByLabelText('Name'), 'DB_PASSWORD');
    expect(screen.getByRole('checkbox', { name: /Secret/ })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: /Secret/ })).toBeDisabled();
  });

  test('choosing a database variable turns the value off and sends a reference', async () => {
    const onSubmit = vi.fn();
    render(<VariableForm busy={false} databases={DB} onSubmit={onSubmit} />);
    await userEvent.type(screen.getByLabelText('Name'), 'HOST');
    await userEvent.selectOptions(screen.getByLabelText('Reference a database variable'), 'PGHOST');
    expect(screen.getByLabelText('Value')).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(onSubmit).toHaveBeenCalledWith({ name: 'HOST', kind: 'reference', variable: 'PGHOST', source: 'main' });
  });

  test('a MySQL project offers the MySQL variables', () => {
    render(<VariableForm busy={false} databases={[{ ref: 'main', label: 'main', mysql: true }]} onSubmit={vi.fn()} />);
    expect(screen.getByRole('option', { name: 'main → MYSQL_HOST' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'main → PGHOST' })).not.toBeInTheDocument();
  });

  test('editing keeps the name fixed and does not fill a secret back in', () => {
    render(<VariableForm editing="API_KEY" initial={{ kind: 'Secret', value: '••••••••' }} busy={false} onSubmit={vi.fn()} />);
    expect(screen.getByLabelText('Name')).toBeDisabled();
    expect(screen.getByLabelText('Name')).toHaveValue('API_KEY');
    expect(screen.getByLabelText('Value')).toHaveValue('');
  });

  test('while saving it does not send twice, and an error is shown', async () => {
    const onSubmit = vi.fn();
    render(<VariableForm busy error="the app changed" onSubmit={onSubmit} />);
    expect(screen.getByRole('alert')).toHaveTextContent('the app changed');
    expect(screen.getByRole('button', { name: 'Add variable' })).toBeDisabled();
  });
});

test('a variable named PORT gets a note that it does not move the port the platform uses', async () => {
  render(<VariableForm busy={false} onSubmit={vi.fn()} />);
  expect(screen.queryByText(PORT_VARIABLE_NOTE)).not.toBeInTheDocument();
  await userEvent.type(screen.getByLabelText('Name'), 'PORT');
  expect(screen.getByText(PORT_VARIABLE_NOTE)).toBeInTheDocument();
});

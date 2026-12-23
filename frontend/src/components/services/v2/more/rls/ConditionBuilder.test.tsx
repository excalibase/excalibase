import { useState } from 'react';
import { describe, expect, test, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { ConditionBuilder } from './ConditionBuilder';

describe('ConditionBuilder', () => {
  test('a half-typed number is marked and leaves the SQL as it was', () => {
    const onChange = vi.fn();
    render(<ConditionBuilder label="USING" sql={'"id" = 5'} columns={['id']} onChange={onChange} />);
    fireEvent.change(screen.getByLabelText('Value'), { target: { value: '-' } });
    expect(screen.getByLabelText('Value')).toHaveAttribute('aria-invalid', 'true');
    expect(onChange).not.toHaveBeenCalled();
  });

  test('a column the table no longer has stays chosen', () => {
    render(<ConditionBuilder label="USING" sql={'"gone" = true'} columns={['id']} onChange={vi.fn()} />);
    expect(screen.getByLabelText('Column')).toHaveValue('gone');
  });

  test('a group goes with its last condition, so no empty brackets are written', () => {
    const onChange = vi.fn();
    render(<ConditionBuilder label="USING" sql={'"id" = 1 AND ("id" = 2)'} columns={['id']} onChange={onChange} />);
    fireEvent.click(screen.getAllByRole('button', { name: 'Remove condition 1' })[1]);
    expect(onChange).toHaveBeenCalledWith('"id" = 1');
  });
});

test('removing a condition with a half-typed number does not hand its text to the next', () => {
  function Harness() {
    const [sql, setSql] = useState('"id" = 1 AND "id" = 2');
    return <ConditionBuilder label="USING" sql={sql} columns={['id']} onChange={setSql} />;
  }
  render(<Harness />);
  fireEvent.change(screen.getAllByLabelText('Value')[0], { target: { value: '7x' } });
  fireEvent.click(screen.getByRole('button', { name: 'Remove condition 1' }));
  expect(screen.getByLabelText('Value')).toHaveValue('2');
  expect(screen.getByLabelText('Value')).toHaveAttribute('aria-invalid', 'false');
});

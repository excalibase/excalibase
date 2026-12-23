import { beforeEach, describe, expect, test, vi } from 'vitest';
import { useState } from 'react';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { BoolExpEditor } from './BoolExpEditor';

const changes = vi.fn();

function Harness({ start }: Readonly<{ start: string }>) {
  const [value, setValue] = useState(start);
  const write = (next: string) => {
    changes(next);
    setValue(next);
  };
  return <BoolExpEditor id="filter" label="Row filter" help="" value={value} columns={['id', 'owner_id', 'total']} onChange={write} />;
}

const written = () => changes.mock.lastCall?.[0] as string;
const stored = () => JSON.parse(written()) as unknown;
const condition = (number: number) => screen.getAllByRole('group', { name: /^Condition/ })[number - 1];

describe('BoolExpEditor Visual tab', () => {
  beforeEach(() => changes.mockClear());

  test('builds a condition from a column, an operator and a value', async () => {
    const u = userEvent.setup();
    render(<Harness start="" />);
    expect(screen.getByText(/No rule chosen/)).toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: 'Add condition' }));
    await u.selectOptions(within(condition(1)).getByLabelText('Column'), 'total');
    await u.selectOptions(within(condition(1)).getByLabelText('Operator'), '_gt');
    await u.selectOptions(within(condition(1)).getByLabelText('Value type'), 'number');
    await u.clear(within(condition(1)).getByLabelText('Value'));
    await u.type(within(condition(1)).getByLabelText('Value'), '-1.5');
    expect(stored()).toEqual({ total: { _gt: -1.5 } });
  });

  test('a half-typed number is marked and does not replace the last one', async () => {
    const u = userEvent.setup();
    render(<Harness start='{"total":{"_gt":10}}' />);
    const value = within(condition(1)).getByLabelText('Value');
    await u.clear(value);
    await u.type(value, 'ten');
    expect(value).toHaveAttribute('aria-invalid', 'true');
    expect(screen.getByText('Not a number')).toBeInTheDocument();
    expect(changes).not.toHaveBeenCalled();
  });

  test('a list is typed with commas, and a session variable is offered as a value', async () => {
    const u = userEvent.setup();
    render(<Harness start='{"owner_id":{"_eq":"a"}}' />);
    await u.selectOptions(within(condition(1)).getByLabelText('Operator'), '_in');
    await u.clear(within(condition(1)).getByLabelText('Value'));
    await u.type(within(condition(1)).getByLabelText('Value'), 'x, y');
    expect(stored()).toEqual({ owner_id: { _in: ['x', 'y'] } });
    await u.selectOptions(within(condition(1)).getByLabelText('Operator'), '_eq');
    await u.selectOptions(within(condition(1)).getByLabelText('Value type'), 'session');
    expect(stored()).toEqual({ owner_id: { _eq: 'X-Excalibase-User-Id' } });
  });

  test('groups join conditions with AND or OR, and nest', async () => {
    const u = userEvent.setup();
    render(<Harness start='{"id":{"_eq":1}}' />);
    await u.selectOptions(screen.getByLabelText('Match'), '_or');
    await u.click(screen.getByRole('button', { name: 'Add group' }));
    const inner = screen.getByRole('group', { name: 'Group' });
    await u.click(within(inner).getByRole('button', { name: 'Add condition' }));
    expect(stored()).toEqual({ _or: [{ id: { _eq: 1 } }, { _and: [{ id: { _eq: '' } }] }] });
    await u.click(screen.getByRole('button', { name: 'Remove group' }));
    expect(stored()).toEqual({ _or: [{ id: { _eq: 1 } }] });
  });

  test('removing the last condition leaves nothing chosen', async () => {
    const u = userEvent.setup();
    render(<Harness start='{"id":{"_eq":1}}' />);
    await u.click(screen.getByRole('button', { name: 'Remove condition 1' }));
    expect(written()).toBe('');
    expect(screen.getByText(/No rule chosen/)).toBeInTheDocument();
  });

  test('"Without any checks" says every row, and the presets show on the Visual tab', async () => {
    const u = userEvent.setup();
    render(<Harness start="" />);
    await u.click(screen.getByRole('button', { name: 'Without any checks' }));
    expect(screen.getByText(/every row/i)).toBeInTheDocument();
    await u.selectOptions(screen.getByLabelText('Owner column for Row filter'), 'owner_id');
    await u.click(screen.getByRole('button', { name: 'Owner only' }));
    expect(within(condition(1)).getByLabelText('Column')).toHaveValue('owner_id');
    await u.click(screen.getByRole('button', { name: 'Require the second step (MFA)' }));
    expect(within(condition(2)).getByLabelText('Column')).toHaveValue('X-Excalibase-Aal');
  });

  test('a session variable as the field takes only the operators the server allows', () => {
    render(<Harness start='{"X-Excalibase-Aal":{"_eq":"aal2"}}' />);
    expect(within(condition(1)).getByLabelText('Operator')).not.toHaveTextContent('_gt');
  });

  test('what the form cannot show stays on the JSON tab', () => {
    render(<Harness start='{"_not":{"id":{"_eq":1}}}' />);
    expect(screen.getByRole('textbox', { name: 'Row filter' })).toBeInTheDocument();
  });
});

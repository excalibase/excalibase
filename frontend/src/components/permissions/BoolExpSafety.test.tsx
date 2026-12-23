import { describe, expect, test, vi } from 'vitest';
import { useState } from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { requireSecondStep, validateBoolExpText } from '../../utils/permissionRules';
import { parseTree } from './boolExpTree';
import { BoolExpEditor } from './BoolExpEditor';

// An access rule never gets wider without the person seeing it (EXC-1140).

const TWICE = '{"owner_id":{"_eq":"X-Excalibase-User-Id"},"owner_id":{"_neq":""}}';
const LABEL = 'Row filter';
const EVERY_ROW_GROUP = { _and: [] };

function Harness({ start, onPending }: Readonly<{ start: string; onPending?: (pending: boolean) => void }>) {
  const [text, setText] = useState(start);
  return (
    <>
      <BoolExpEditor id="filter" label={LABEL} help="h" value={text} columns={['id', 'flag']} onChange={setText} onPendingChange={onPending} />
      <output data-testid="stored">{text}</output>
    </>
  );
}
const stored = () => JSON.parse(screen.getByTestId('stored').textContent ?? '');
const value = () => screen.getByLabelText('Value');

describe('a key written twice', () => {
  test('is refused by the Visual tab and by Save, and a preset leaves the text alone', () => {
    expect(parseTree(TWICE)).toMatchObject({ ok: false, error: expect.stringContaining('written twice') });
    expect(validateBoolExpText(TWICE).error).toContain('written twice');
    expect(requireSecondStep(TWICE)).toBe(TWICE);
  });
});

describe('an empty group', () => {
  test.each([{ _and: [] }, { _or: [{ id: { _eq: 1 } }, EVERY_ROW_GROUP] }, { _or: [{ id: { _eq: 1 } }, {}] }])('%j stays on the JSON tab', (expression) => {
    expect(parseTree(JSON.stringify(expression))).toMatchObject({ ok: false });
  });

  test('is never built: a new group holds a condition and goes with its last one', async () => {
    const u = userEvent.setup();
    render(<Harness start='{"_or":[{"id":{"_eq":1}}]}' />);
    await u.click(screen.getByRole('button', { name: 'Add group' }));
    expect(stored()).toEqual({ _or: [{ id: { _eq: 1 } }, { _and: [{ id: { _eq: '' } }] }] });
    await u.click(within(screen.getByRole('group', { name: 'Group' })).getByRole('button', { name: 'Remove condition 1' }));
    expect(stored()).toEqual({ _or: [{ id: { _eq: 1 } }] });
  });
});

describe('typed text that is not a value yet', () => {
  test('is reported as pending and holds the JSON tab until it is one', async () => {
    const u = userEvent.setup();
    const onPending = vi.fn();
    render(<Harness start='{"id":{"_eq":5}}' onPending={onPending} />);
    await u.type(value(), 'x');
    expect(onPending).toHaveBeenLastCalledWith(true);
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(screen.getByRole('tab', { name: 'Visual' })).toHaveAttribute('aria-selected', 'true');
    await u.type(value(), '{Backspace}');
    expect(onPending).toHaveBeenLastCalledWith(false);
  });

  test.each([['{"id":{"_eq":5}}', '12345678901234567890'], ['{"flag":{"_in":[true]}}', 'tru']])('%s refuses %s rather than change it', (start, typed) => {
    render(<Harness start={start} />);
    fireEvent.change(value(), { target: { value: typed } });
    expect(value()).toHaveAttribute('aria-invalid', 'true');
  });
});

describe('an empty exclusion list', () => {
  test('is an unfinished value: it is said, and the JSON tab is held', async () => {
    const u = userEvent.setup();
    const onPending = vi.fn();
    render(<Harness start='{"id":{"_eq":""}}' onPending={onPending} />);
    await u.selectOptions(screen.getByLabelText('Operator'), '_nin');
    expect(screen.getByText('Type at least one value')).toBeInTheDocument();
    expect(onPending).toHaveBeenLastCalledWith(true);
    expect(validateBoolExpText(screen.getByTestId('stored').textContent ?? '').error).toContain('every row');
  });

  test.each(['number', 'boolean'])('a %s list can be built', async (type) => {
    const u = userEvent.setup();
    render(<Harness start='{"id":{"_in":["a"]}}' />);
    await u.selectOptions(screen.getByLabelText('Value type'), type);
    expect(screen.getByLabelText('Value type')).toHaveValue(type);
    expect(stored()).toEqual({ id: { _in: [type === 'number' ? 0 : true] } });
  });
});

test('the second-step preset leaves a number it would round alone', () => {
  const text = '{"id":{"_eq":12345678901234567}}';
  expect(requireSecondStep(text)).toBe(text);
});

test('an empty comparison object stays on the JSON tab', () => {
  expect(parseTree('{"id":{}}')).toMatchObject({ ok: false });
});

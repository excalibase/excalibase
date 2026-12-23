import { describe, expect, test } from 'vitest';
import { useState } from 'react';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { validateBoolExpText } from '../../utils/permissionRules';
import { BoolExpEditor } from './BoolExpEditor';

// Random rules and random edits (EXC-1140): what would be saved is what the screen shows, and it never
// matches every row unless "Without any checks" was chosen.

type Exp = Record<string, unknown>;
type Truth = 'all' | 'none' | 'some';

// The engine's reading (BoolExpParser and FilterCompiler): {} and an empty _and are TRUE, an empty _or and
// _in [] are FALSE, _nin [] is TRUE, _not turns one into the other. A pattern of only % takes every value.
function comparison(op: string, value: unknown): Truth {
  if (op === '_nin' && Array.isArray(value) && value.length === 0) return 'all';
  if (op === '_in' && Array.isArray(value) && value.length === 0) return 'none';
  if (op === '_like' && typeof value === 'string' && /^%+$/.test(value)) return 'all';
  return 'some';
}
const both = (parts: Truth[]): Truth => {
  if (parts.includes('none')) return 'none';
  return parts.every((part) => part === 'all') ? 'all' : 'some';
};
const either = (parts: Truth[]): Truth => {
  if (parts.includes('all')) return 'all';
  return parts.every((part) => part === 'none') ? 'none' : 'some';
};
function truth(exp: Exp): Truth {
  return both(Object.entries(exp).map(([key, value]) => {
    if (key === '_and') return both((value as Exp[]).map(truth));
    if (key === '_or') return either((value as Exp[]).map(truth));
    return both(Object.entries(value as Exp).map(([op, operand]) => comparison(op, operand)));
  }));
}

function random(seed: number) {
  let state = seed;
  return (below: number) => {
    state = (state * 48271) % 2147483647;
    return state % below;
  };
}
type Pick = ReturnType<typeof random>;
const one = <T,>(pick: Pick, list: readonly T[]): T => list[pick(list.length)];

const LEAVES: Exp[] = [
  { id: { _eq: 1 } }, { id: { _lte: 100 } }, { id: { _in: [1, 2] } }, { flag: { _eq: true } }, { flag: { _nin: ['a'] } },
  { id: { _eq: '' } }, { id: { _is_null: false } }, { 'X-Excalibase-Aal': { _eq: 'aal2' } },
];
function tree(pick: Pick, depth: number): Exp {
  if (depth > 1 || pick(2) === 0) return one(pick, LEAVES);
  return { [one(pick, ['_and', '_or'])]: Array.from({ length: 1 + pick(2) }, () => tree(pick, depth + 1)) };
}

const TYPED = ['', 'x', '5', '1x', '-', 'tru', 'true', 'false', '12345678901234567', '1,2', 'a, b', '%', 'X-Excalibase-User-Id'];
const BUTTONS = /^(Add condition|Add group|Remove group|Remove condition \d+|Without any checks|Require the second step \(MFA\)|Owner only)$/;

// What the Visual tab says, read from its controls; null while a field there is not a value yet.
function onScreen(group: Element): Exp {
  const match = group.querySelector<HTMLSelectElement>(':scope > select[aria-label="Match"]');
  const items = [...group.querySelectorAll(':scope > [role="group"]')].map((item) => {
    if (item.getAttribute('aria-label') === 'Group') return onScreen(item.firstElementChild!);
    const field = (label: string) => item.querySelector<HTMLSelectElement>(`[aria-label="${label}"]`)!;
    const op = field('Comparison').value;
    const shown = field('Value').value;
    const type = field('Value type')?.value;
    const scalar = (text: string) => {
      if (type === 'number') return Number(text);
      return type === 'boolean' || op === '_is_null' ? text === 'true' : text;
    };
    const list = (op === '_in' || op === '_nin') && type !== 'session';
    const value = list ? shown.split(',').map((part) => part.trim()).filter(Boolean).map(scalar) : scalar(shown);
    return { [field('Column').value]: { [op]: value } };
  });
  return match ? { [match.value]: items } : { _and: items };
}
const plain = (exp: Exp): Exp => {
  const only = exp._and as Exp[] | undefined;
  return only?.length === 1 && !('_and' in only[0]) && !('_or' in only[0]) ? only[0] : exp;
};

let pending = false;
function Harness({ start }: Readonly<{ start: string }>) {
  const [text, setText] = useState(start);
  return (
    <>
      <BoolExpEditor id="filter" label="Row filter" help="h" value={text} columns={['id', 'flag']} onChange={setText}
        onPendingChange={(next) => { pending = next; }} />
      <output data-testid="stored">{text}</output>
    </>
  );
}

function edit(pick: Pick): string {
  const owner = screen.getByRole('combobox', { name: 'Owner column for Row filter' });
  const buttons = screen.queryAllByRole('button', { name: BUTTONS }).filter((button) => !(button as HTMLButtonElement).disabled);
  const panel = screen.queryByRole('tablist')!.parentElement!;
  const selects = [...panel.querySelectorAll('select')];
  const inputs = [...panel.querySelectorAll('input')];
  const kind = pick(10);
  if (kind < 5 && selects.length) {
    const select = one(pick, selects);
    const option = one(pick, [...select.options]).value;
    fireEvent.change(select, { target: { value: option } });
    return `${select.getAttribute('aria-label')}=${option}`;
  }
  if (kind < 7 && inputs.length) {
    const typed = one(pick, TYPED);
    fireEvent.change(one(pick, inputs), { target: { value: typed } });
    return `type ${JSON.stringify(typed)}`;
  }
  if (kind === 7 && pick(3) === 0) {
    fireEvent.change(owner, { target: { value: 'id' } });
    return 'owner column';
  }
  const button = one(pick, buttons);
  const name = button.textContent!;
  fireEvent.click(button);
  return name;
}

// Whatever Save would send now is what the screen shows, and is not every row unless that was chosen.
function holds(switched: boolean, told: string) {
  const saved = screen.getByTestId('stored').textContent ?? '';
  const allowed = !pending && saved.trim() !== '' && validateBoolExpText(saved).error === null;
  if (!allowed) return;
  if (saved === '{}') {
    expect(switched, told).toBe(true);
    return;
  }
  const exp = JSON.parse(saved) as Exp;
  expect(truth(exp), `${told} saved ${saved}`).not.toBe('all');
  const addButtons = screen.queryAllByRole('button', { name: 'Add condition' });
  if (!addButtons.length) return;
  const root = addButtons.at(-1)!.parentElement!.parentElement!;
  expect(plain(onScreen(root)), told).toEqual(plain('_and' in exp || '_or' in exp ? exp : { _and: [exp] }));
}

describe('the row filter builder under random edits', () => {
  test.each(Array.from({ length: 60 }, (_, at) => at + 1))('seed %i', (seed) => {
    const pick = random(seed * 7919);
    const start = one(pick, ['', '', '{}', JSON.stringify(tree(pick, 0))]);
    pending = false;
    render(<Harness start={start} />);
    let switched = start === '{}';
    const done: string[] = [start];
    for (let step = 0; step < 25; step += 1) {
      const action = edit(pick);
      done.push(action);
      if (action === 'Without any checks') switched = true;
      holds(switched, done.join(' > '));
    }
    cleanup();
  });

  test('the screen reader in this test reads the editor', () => {
    const start = '{"_or":[{"id":{"_in":[1,2]}},{"flag":{"_eq":true}}]}';
    render(<Harness start={start} />);
    const root = within(document.body).getAllByRole('button', { name: 'Add condition' }).at(-1)!.parentElement!.parentElement!;
    expect(onScreen(root)).toEqual(JSON.parse(start));
  });
});

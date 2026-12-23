import { useState } from 'react';
import { USER_ID_VARIABLE, isSessionVariable } from '../../utils/permissionRules';
import type { Parsed } from '../policyEditor/VisualJsonEditor';
import { usePendingInput } from '../policyEditor/pendingInput';
import { LIST_OPERATORS, type Operand, type Rule, type Scalar } from './boolExpTree';

export type ValueType = 'text' | 'number' | 'boolean' | 'session';

const TYPE_LABELS: Record<ValueType, string> = { text: 'Text', number: 'Number', boolean: 'True/false', session: 'Session variable' };
const STARTS: Record<ValueType, Scalar> = { text: '', number: 0, boolean: true, session: USER_ID_VARIABLE };

export function valueType(value: Operand): ValueType {
  const sample = Array.isArray(value) ? value[0] ?? '' : value;
  if (typeof sample === 'number') return 'number';
  if (typeof sample === 'boolean') return 'boolean';
  return isSessionVariable(sample) ? 'session' : 'text';
}

function scalarOf(type: ValueType, text: string): Parsed<Scalar> {
  if (type === 'number') {
    const number = Number(text);
    if (!text.trim() || !Number.isFinite(number)) return { ok: false, error: 'Not a number' };
    // A larger whole number would be rounded to another one.
    const exact = !Number.isInteger(number) || Number.isSafeInteger(number);
    return exact ? { ok: true, value: number } : { ok: false, error: 'Too large to keep exactly; write it on the JSON tab' };
  }
  if (type === 'boolean') {
    const word = text.trim();
    return word === 'true' || word === 'false' ? { ok: true, value: word === 'true' } : { ok: false, error: 'Write true or false' };
  }
  return { ok: true, value: text };
}

function listOf(type: ValueType, text: string): Parsed<Operand> {
  const items = text.split(',').map((item) => item.trim()).filter(Boolean).map((item) => scalarOf(type, item));
  // An empty list under _nin matches every row, so a list is written only once it holds a value.
  if (items.length === 0) return { ok: false, error: 'Type at least one value' };
  const bad = items.find((item) => !item.ok);
  return bad && !bad.ok ? bad : { ok: true, value: items.flatMap((item) => (item.ok ? [item.value] : [])) };
}

const shownAs = (value: Operand) => (Array.isArray(value) ? value.join(', ') : String(value));

interface DraftProps {
  readonly value: Operand;
  readonly read: (text: string) => Parsed<Operand>;
  readonly onCommit: (value: Operand) => void;
}

// The text as typed, so "-", "1." or "a," can be typed on the way to a value. Only a complete value is written.
function DraftInput({ value, read, onCommit }: DraftProps) {
  const [draft, setDraft] = useState(() => shownAs(value));
  // Only typing can leave a field unfinished: what arrived, an empty list included, is the rule as it stands.
  const [edited, setEdited] = useState(false);
  const typed = read(draft);
  const unfinished = edited && !typed.ok;
  usePendingInput(unfinished);
  const current = !typed.ok || JSON.stringify(typed.value) === JSON.stringify(value);
  const change = (text: string) => {
    setEdited(true);
    setDraft(text);
    const next = read(text);
    if (next.ok) onCommit(next.value);
  };
  return (
    <span className="flex min-w-0 flex-1 flex-col gap-1">
      <input aria-label="Value" className="inp w-full" value={current ? draft : shownAs(value)} aria-invalid={unfinished} onChange={(e) => change(e.target.value)} />
      {unfinished && <span className="text-xs text-bad-text">{typed.ok ? null : typed.error}</span>}
    </span>
  );
}

export function RuleValue({ rule, onChange }: Readonly<{ rule: Rule; onChange: (value: Operand) => void }>) {
  if (rule.op === '_is_null') {
    return (
      <select aria-label="Value" className="inp" value={String(rule.value)} onChange={(e) => onChange(e.target.value === 'true')}>
        <option value="true">is empty</option>
        <option value="false">is not empty</option>
      </select>
    );
  }
  const list = LIST_OPERATORS.has(rule.op);
  const type = valueType(rule.value);
  const textOnly = rule.op === '_like' || rule.op === '_nlike' || isSessionVariable(rule.field);
  const types: ValueType[] = textOnly ? ['text', 'session'] : ['text', 'number', 'boolean', 'session'];
  // A number or true/false list starts with one value on screen: an empty list has no type to keep.
  const retype = (next: ValueType) => {
    if (!list || next === 'session') onChange(STARTS[next]);
    else onChange(next === 'text' ? [] : [STARTS[next]]);
  };
  // A session variable holds a list as one name; anything else under _in is typed with commas.
  const asList = list && type !== 'session';
  return (
    <>
      <select aria-label="Value type" className="inp" value={type} onChange={(e) => retype(e.target.value as ValueType)}>
        {types.map((one) => <option key={one} value={one}>{TYPE_LABELS[one]}</option>)}
      </select>
      {type === 'boolean' && !asList
        ? (
          <select aria-label="Value" className="inp" value={String(rule.value)} onChange={(e) => onChange(e.target.value === 'true')}>
            <option value="true">true</option>
            <option value="false">false</option>
          </select>
        )
        : <DraftInput key={`${rule.field} ${rule.op} ${type}`} value={rule.value} onCommit={onChange}
          read={(text) => (asList ? listOf(type, text) : scalarOf(type, text))} />}
    </>
  );
}

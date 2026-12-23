import { useState } from 'react';
import { EMPTY_GROUP, NUMBER, OPERATORS, TAKES_NONE, formatSql, parseSql, type Condition, type Group, type Join, type Node, type Operator, type Value, type ValueKind } from './rlsSql';
import { usePendingInput } from '../../../../policyEditor/pendingInput';

const SMALL = 'btn !min-h-8 !px-2.5 !py-1';
const KIND_LABELS: Record<ValueKind, string> = { text: 'Text', number: 'Number', boolean: 'True/false', user: 'Current database role', setting: 'Session setting' };
const STARTS: Record<ValueKind, Value> = {
  text: { kind: 'text', text: '' }, number: { kind: 'number', text: '0' }, boolean: { kind: 'boolean', text: 'true' },
  user: { kind: 'user', text: '' }, setting: { kind: 'setting', text: '' },
};

const pathOf = (path: string, position: number) => `${path}.${position}`;

// A number is written only once it is one, so "-" can be typed on the way to "-7".
function NumberInput({ text, onChange }: Readonly<{ text: string; onChange: (text: string) => void }>) {
  const [draft, setDraft] = useState(text);
  const valid = NUMBER.test(draft);
  usePendingInput(!valid);
  const change = (next: string) => {
    setDraft(next);
    if (NUMBER.test(next)) onChange(next);
  };
  return <input aria-label="Value" className="inp w-28" inputMode="decimal" aria-invalid={!valid} value={valid ? text : draft} onChange={(e) => change(e.target.value)} />;
}

function ValueFields({ value, onChange }: Readonly<{ value: Value; onChange: (next: Value) => void }>) {
  const set = (text: string) => onChange({ ...value, text });
  return (
    <>
      <select aria-label="Value type" className="inp" value={value.kind} onChange={(e) => onChange(STARTS[e.target.value as ValueKind])}>
        {Object.entries(KIND_LABELS).map(([kind, label]) => <option key={kind} value={kind}>{label}</option>)}
      </select>
      {value.kind === 'number' && <NumberInput text={value.text} onChange={set} />}
      {value.kind === 'boolean' && (
        <select aria-label="Value" className="inp" value={value.text} onChange={(e) => set(e.target.value)}>
          <option value="true">true</option>
          <option value="false">false</option>
        </select>
      )}
      {(value.kind === 'text' || value.kind === 'setting') && (
        <input aria-label="Value" className="inp min-w-0 flex-1" placeholder={value.kind === 'setting' ? 'setting name' : ''} value={value.text} onChange={(e) => set(e.target.value)} />
      )}
    </>
  );
}

// The values a condition keeps when its operator changes.
function valuesFor(op: Operator, values: readonly Value[]): readonly Value[] {
  if (TAKES_NONE.includes(op)) return [];
  const kept = values.length > 0 ? values : [STARTS.text];
  return op === 'IN' ? kept : kept.slice(0, 1);
}

function ConditionFields({ number, condition, columns, onChange, onRemove }: Readonly<{
  number: number; condition: Condition; columns: readonly string[]; onChange: (next: Condition) => void; onRemove: () => void;
}>) {
  const names = [...new Set([...columns, condition.column])];
  const setValue = (position: number, next: Value) => onChange({ ...condition, values: condition.values.map((value, at) => (at === position ? next : value)) });
  return (
    <div className="flex flex-wrap items-center gap-2">
      <select aria-label="Column" className="inp" value={condition.column} onChange={(e) => onChange({ ...condition, column: e.target.value })}>
        {names.map((name) => <option key={name} value={name}>{name}</option>)}
      </select>
      <select aria-label="Comparison" className="inp" value={condition.op}
        onChange={(e) => onChange({ ...condition, op: e.target.value as Operator, values: valuesFor(e.target.value as Operator, condition.values) })}>
        {OPERATORS.map((op) => <option key={op} value={op}>{op}</option>)}
      </select>
      {condition.values.map((value, position) => <ValueFields key={pathOf('value', position)} value={value} onChange={(next) => setValue(position, next)} />)}
      {condition.op === 'IN' && <button type="button" className={SMALL} onClick={() => onChange({ ...condition, values: [...condition.values, STARTS[condition.values[0].kind]] })}>Add value</button>}
      <button type="button" className={SMALL} aria-label={`Remove condition ${number}`} onClick={onRemove}>Remove</button>
    </div>
  );
}

function GroupFields({ group, path, columns, onChange }: Readonly<{ group: Group; path: string; columns: readonly string[]; onChange: (next: Group) => void }>) {
  const fresh: Condition = { type: 'condition', column: columns[0] ?? 'id', op: '=', values: [STARTS.text] };
  // A half-typed number is held by its row, so each needs a key that survives the removal of another. Rows also
  // arrive from the SQL box, which gives the new ones a key here.
  const [keys, setKeys] = useState<readonly number[]>(() => group.items.map((_, at) => at));
  if (keys.length < group.items.length) {
    const next = Math.max(-1, ...keys) + 1;
    setKeys([...keys, ...group.items.slice(keys.length).map((_, at) => next + at)]);
  }
  const replace = (position: number, next: Node) => onChange({ ...group, items: group.items.map((item, at) => (at === position ? next : item)) });
  const remove = (position: number) => {
    setKeys(keys.filter((_, at) => at !== position));
    onChange({ ...group, items: group.items.filter((_, at) => at !== position) });
  };
  const add = (item: Node) => onChange({ ...group, items: [...group.items, item] });
  // A group left with nothing would be "()", which is not SQL, so it goes with its last condition.
  const replaceGroup = (position: number, next: Group) => (next.items.length === 0 ? remove(position) : replace(position, next));

  const shown = (item: Node, position: number) => {
    if (item.type === 'condition') {
      return <ConditionFields key={pathOf(path, keys[position] ?? position)} number={position + 1} condition={item} columns={columns}
        onChange={(next) => replace(position, next)} onRemove={() => remove(position)} />;
    }
    return (
      <div key={pathOf(path, keys[position] ?? position)} className="space-y-2 rounded-lg border border-border-primary p-2">
        <GroupFields group={item} path={pathOf(path, keys[position] ?? position)} columns={columns} onChange={(next) => replaceGroup(position, next)} />
        <button type="button" className={SMALL} onClick={() => remove(position)}>Remove group</button>
      </div>
    );
  };

  return (
    <div className="space-y-2">
      {group.items.length > 1 && (
        <select aria-label="Match" className="inp" value={group.join} onChange={(e) => onChange({ ...group, join: e.target.value as Join })}>
          <option value="AND">All of these (AND)</option>
          <option value="OR">Any of these (OR)</option>
        </select>
      )}
      {group.items.map((item, position) => shown(item, position))}
      <div className="flex flex-wrap gap-2">
        <button type="button" className={SMALL} onClick={() => add(fresh)}>Add condition</button>
        <button type="button" className={SMALL} onClick={() => add({ ...EMPTY_GROUP, items: [fresh] })}>Add group</button>
      </div>
    </div>
  );
}

// Builds the expression in the text box under it, which is the SQL that is sent.
export function ConditionBuilder({ label, sql, columns, onChange }: Readonly<{ label: string; sql: string; columns: readonly string[]; onChange: (sql: string) => void }>) {
  const group = parseSql(sql);
  return (
    <fieldset aria-label={`${label} builder`} className="space-y-2">
      {group?.items.length === 0 && <p className="text-xs text-text-tertiary">No condition. The policy is created without this clause.</p>}
      {group
        ? <GroupFields group={group} path={label} columns={columns} onChange={(next) => onChange(formatSql(next))} />
        : <p className="text-xs text-text-tertiary">The builder cannot show this SQL. Edit it in the box below.</p>}
    </fieldset>
  );
}

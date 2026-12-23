import { useState } from 'react';
import { USER_ID_VARIABLE, isSessionVariable } from '../../utils/permissionRules';
import { RuleValue } from './RuleValue';
import {
  COLUMN_OPERATORS, LIST_OPERATORS, SESSION_OPERATORS, type Group, type Join, type Node, type Operand, type Rule, type Tree,
} from './boolExpTree';

const SMALL = 'btn !min-h-8 !px-2.5 !py-1';
const SESSION_FIELDS = [USER_ID_VARIABLE, 'X-Excalibase-Aal'];
const OPERATOR_LABELS: Record<string, string> = {
  _eq: 'equals (_eq)', _neq: 'does not equal (_neq)', _gt: 'greater than (_gt)', _gte: 'at least (_gte)', _lt: 'less than (_lt)',
  _lte: 'at most (_lte)', _in: 'is one of (_in)', _nin: 'is none of (_nin)', _like: 'matches (_like)', _nlike: 'does not match (_nlike)',
  _is_null: 'is empty (_is_null)',
};
const EMPTY_GROUP: Group = { type: 'group', join: '_and', items: [] };

// The value a rule keeps when its operator changes to one of another shape.
function valueFor(op: string, value: Operand): Operand {
  if (op === '_is_null') return true;
  const session = typeof value === 'string' && isSessionVariable(value);
  if (LIST_OPERATORS.has(op)) {
    if (Array.isArray(value) || session) return value;
    return value === '' || typeof value === 'boolean' ? [] : [value];
  }
  const first = Array.isArray(value) ? value[0] ?? '' : value;
  return op === '_like' || op === '_nlike' ? String(first) : first;
}

const pathOf = (path: string, position: number) => `${path}.${position}`;

function RuleFields({ number, rule, columns, onChange, onRemove }: Readonly<{
  number: number; rule: Rule; columns: readonly string[]; onChange: (next: Rule) => void; onRemove: () => void;
}>) {
  const operators = isSessionVariable(rule.field) ? SESSION_OPERATORS : COLUMN_OPERATORS;
  const fields = [...new Set([...columns, ...SESSION_FIELDS, rule.field])];
  const changeField = (field: string) => {
    const allowed = isSessionVariable(field) ? SESSION_OPERATORS : COLUMN_OPERATORS;
    const keeps = allowed.includes(rule.op) && !isSessionVariable(field);
    onChange({ ...rule, field, op: keeps ? rule.op : '_eq', value: keeps ? rule.value : '' });
  };
  return (
    <fieldset aria-label={`Condition ${number}`} className="flex min-w-0 flex-wrap items-start gap-2">
      <select aria-label="Column" className="inp" value={rule.field} onChange={(e) => changeField(e.target.value)}>
        {fields.map((field) => <option key={field} value={field}>{field}</option>)}
      </select>
      <select aria-label="Comparison" className="inp" value={rule.op} onChange={(e) => onChange({ ...rule, op: e.target.value, value: valueFor(e.target.value, rule.value) })}>
        {operators.map((op) => <option key={op} value={op}>{OPERATOR_LABELS[op]}</option>)}
      </select>
      <RuleValue rule={rule} onChange={(value) => onChange({ ...rule, value })} />
      <button type="button" className={SMALL} aria-label={`Remove condition ${number}`} onClick={onRemove}>Remove</button>
    </fieldset>
  );
}

function GroupFields({ group, path, columns, onChange }: Readonly<{ group: Group; path: string; columns: readonly string[]; onChange: (next: Group) => void }>) {
  // What is typed in a row is held by the row, so each needs a key that survives the removal of another. Rows can
  // also be added from outside (a preset), which gives the new ones a key here.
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
  const newRule: Rule = { type: 'rule', field: columns[0] ?? USER_ID_VARIABLE, op: '_eq', value: '' };
  // A group with nothing in it matches every row, so it goes with its last condition.
  const replaceGroup = (position: number, next: Group) => (next.items.length === 0 ? remove(position) : replace(position, next));

  const shown = (item: Node, position: number) => {
    if (item.type === 'rule') {
      return <RuleFields key={pathOf(path, keys[position] ?? position)} number={position + 1} rule={item} columns={columns}
        onChange={(next) => replace(position, next)} onRemove={() => remove(position)} />;
    }
    return (
      <fieldset key={pathOf(path, keys[position] ?? position)} aria-label="Group" className="min-w-0 space-y-2 rounded-lg border border-border-primary p-2">
        <GroupFields group={item} path={pathOf(path, keys[position] ?? position)} columns={columns} onChange={(next) => replaceGroup(position, next)} />
        <button type="button" className={SMALL} onClick={() => remove(position)}>Remove group</button>
      </fieldset>
    );
  };

  return (
    <div className="space-y-2">
      {group.items.length > 0 && (
        <select aria-label="Match" className="inp" value={group.join} onChange={(e) => onChange({ ...group, join: e.target.value as Join })}>
          <option value="_and">All of these (AND)</option>
          <option value="_or">Any of these (OR)</option>
        </select>
      )}
      {group.items.map((item, position) => shown(item, position))}
      <div className="flex flex-wrap gap-2">
        <button type="button" className={SMALL} onClick={() => add(newRule)}>Add condition</button>
        <button type="button" className={SMALL} onClick={() => add({ ...EMPTY_GROUP, items: [newRule] })}>Add group</button>
      </div>
    </div>
  );
}

export function BoolExpVisual({ tree, columns, onChange }: Readonly<{ tree: Tree; columns: readonly string[]; onChange: (next: Tree) => void }>) {
  const root = tree.kind === 'rules' ? tree.root : EMPTY_GROUP;
  const change = (next: Group) => onChange(next.items.length === 0 ? { kind: 'none' } : { kind: 'rules', root: next });
  return (
    <div className="space-y-2">
      {tree.kind === 'none' && <p className="text-xs text-text-tertiary">No rule chosen yet.</p>}
      {tree.kind === 'all' && <p className="text-xs text-text-tertiary">Without any checks: every row.</p>}
      <GroupFields group={root} path="rule" columns={columns} onChange={change} />
    </div>
  );
}

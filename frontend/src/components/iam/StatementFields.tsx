import { useState } from 'react';
import type { PolicyStatement } from '../../api/iam';
import type { ResourceOption } from './policyDocument';
import { usePendingInput } from '../policyEditor/pendingInput';

const FIELD = 'inp w-full';
const SMALL = 'btn !min-h-8 !px-2.5 !py-1';

const without = (list: readonly string[], item: string) => list.filter((entry) => entry !== item);
const serviceOf = (action: string) => action.split(':')[0];

function Chips({ items, onRemove }: Readonly<{ items: readonly string[]; onRemove: (item: string) => void }>) {
  return (
    <ul className="flex flex-wrap gap-1.5">
      {items.map((item) => (
        <li key={item} className="flex items-center gap-1.5 rounded-lg border border-border-secondary bg-bg-secondary px-2 py-1 font-mono text-xs">
          <span className="break-all">{item}</span>
          <button type="button" aria-label={`Remove ${item}`} className="text-text-secondary hover:text-text-primary" onClick={() => onRemove(item)}>×</button>
        </li>
      ))}
    </ul>
  );
}

// Pick a service, then tick actions of it; the search narrows the ticks. "<service>:*" is every action of it.
function ActionPicker({ catalogue, selected, onChange }: Readonly<{ catalogue: readonly string[]; selected: readonly string[]; onChange: (next: string[]) => void }>) {
  const services = [...new Set(catalogue.map(serviceOf))];
  const [picked, setPicked] = useState('');
  const [search, setSearch] = useState('');
  const service = picked || services[0] || '';
  const offered = [`${service}:*`, ...catalogue.filter((action) => serviceOf(action) === service)]
    .filter((action) => action.toLowerCase().includes(search.trim().toLowerCase()));
  const toggle = (action: string) => onChange(selected.includes(action) ? without(selected, action) : [...selected, action]);

  return (
    <div className="space-y-2">
      <span className="text-xs text-text-secondary">Actions</span>
      <Chips items={selected} onRemove={(action) => onChange(without(selected, action))} />
      {service && (
        <>
          <div className="flex flex-wrap gap-2">
            <select aria-label="Service" className="inp" value={service} onChange={(e) => setPicked(e.target.value)}>
              {services.map((name) => <option key={name} value={name}>{name}</option>)}
            </select>
            <input aria-label="Search actions" placeholder="Search actions" className="inp flex-1" value={search} onChange={(e) => setSearch(e.target.value)} />
          </div>
          <div className="grid max-h-48 grid-cols-1 gap-1 overflow-y-auto rounded-lg border border-border-primary p-2 sm:grid-cols-2">
            {offered.map((action) => (
              <label key={action} className="flex items-center gap-2 font-mono text-xs">
                <input type="checkbox" checked={selected.includes(action)} onChange={() => toggle(action)} />
                <span className="break-all">{action}</span>
              </label>
            ))}
          </div>
        </>
      )}
    </div>
  );
}

function ResourcePicker({ options, selected, onChange }: Readonly<{ options: readonly ResourceOption[]; selected: readonly string[]; onChange: (next: string[]) => void }>) {
  const [typed, setTyped] = useState('');
  usePendingInput(typed.trim() !== '');
  const add = (resource: string) => {
    if (resource && !selected.includes(resource)) onChange([...selected, resource]);
  };
  const addTyped = () => {
    add(typed.trim());
    setTyped('');
  };
  return (
    <div className="space-y-2">
      <span className="text-xs text-text-secondary">Resources</span>
      <Chips items={selected} onRemove={(resource) => onChange(without(selected, resource))} />
      <select aria-label="Add resource" className={FIELD} value="" onChange={(e) => add(e.target.value)}>
        <option value="">Add a project or service…</option>
        {options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
      </select>
      <div className="flex gap-2">
        <input aria-label="Other resource" placeholder="Or type one, e.g. project/{id}/*" className="inp flex-1" value={typed} onChange={(e) => setTyped(e.target.value)} />
        <button type="button" className={SMALL} onClick={addTyped} disabled={!typed.trim()}>Add</button>
      </div>
    </div>
  );
}

interface Props {
  readonly number: number;
  readonly statement: PolicyStatement;
  readonly catalogue: readonly string[];
  readonly resources: readonly ResourceOption[];
  readonly onChange: (next: PolicyStatement) => void;
  readonly onRemove: () => void;
}

export function StatementFields({ number, statement, catalogue, resources, onChange, onRemove }: Props) {
  return (
    <fieldset className="space-y-3 rounded-lg border border-border-primary p-3">
      <legend className="px-1 text-xs font-semibold text-text-primary">Statement {number}</legend>
      <div className="flex flex-wrap items-end gap-2">
        <label className="flex flex-col text-xs text-text-secondary"><span>Effect</span>
          <select aria-label="Effect" className="inp" value={statement.effect} onChange={(e) => onChange({ ...statement, effect: e.target.value as PolicyStatement['effect'] })}>
            <option value="allow">Allow</option>
            <option value="deny">Deny</option>
          </select>
        </label>
        <button type="button" className={`${SMALL} ml-auto`} aria-label={`Remove statement ${number}`} onClick={onRemove}>Remove</button>
      </div>
      <ActionPicker catalogue={catalogue} selected={statement.actions} onChange={(actions) => onChange({ ...statement, actions })} />
      <ResourcePicker options={resources} selected={statement.resources} onChange={(next) => onChange({ ...statement, resources: next })} />
    </fieldset>
  );
}

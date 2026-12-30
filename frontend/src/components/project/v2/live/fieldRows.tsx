import { useState } from 'react';
import { canBeDeclared, FIELD_TYPES, NAME_RULE, type FieldType, type ProposedField } from '../../../../utils/collectionFields';

// The rows of a field list, shared by switching on and by changing the fields.

export function FieldRow({ field, onChange }: { readonly field: ProposedField; readonly onChange: (next: ProposedField) => void }) {
  return (
    <li className="flex items-center gap-2">
      <label className="flex min-w-0 flex-1 items-center gap-2 text-[13px]">
        <input type="checkbox" checked={field.shown} onChange={(e) => onChange({ ...field, shown: e.target.checked })} />
        <code className="truncate">{field.name}</code>
        {field.sensitive && <span className="text-xs text-warn-text">looks secret, so it is not ticked</span>}
      </label>
      <select className="inp" aria-label={`Type of ${field.name}`} value={field.type} onChange={(e) => onChange({ ...field, type: e.target.value as FieldType })}>
        {FIELD_TYPES.map((type) => <option key={type} value={type}>{type}</option>)}
      </select>
    </li>
  );
}

export function AddField({ taken, onAdd }: { readonly taken: readonly string[]; readonly onAdd: (name: string) => void }) {
  const [name, setName] = useState('');
  const usable = canBeDeclared(name) && name !== 'id' && !taken.includes(name);
  return (
    <div className="flex flex-wrap items-center gap-2">
      <input className="inp font-mono" aria-label="New field" placeholder="field name" value={name} onChange={(e) => setName(e.target.value)} />
      <button type="button" className="btn" disabled={!usable} onClick={() => { onAdd(name); setName(''); }}>Add field</button>
      {name && !usable && <span className="text-xs text-text-tertiary">{NAME_RULE} id and names already listed are taken.</span>}
    </div>
  );
}

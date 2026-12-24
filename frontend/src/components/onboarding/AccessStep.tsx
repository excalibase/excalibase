import { useState } from 'react';
import { Link } from 'react-router-dom';
import { deleteTablePermission, putTablePermission, apiErrorMessage, type PermissionDocument } from '../../api/permissions';
import { permissionsKey } from '../../hooks/usePermissions';
import { useQueryClient } from '@tanstack/react-query';
import { fullAccess, tableKey } from '../../utils/permissionModel';
import { rolesReading, type TableRef } from './onboardingModel';

const ROLES = [
  { role: 'anon', label: 'Anyone, no sign-in or key needed (anon)' },
  { role: 'user', label: 'Signed-in users (user)' },
] as const;

interface Props {
  readonly projectId: string;
  readonly table?: TableRef;
  readonly doc?: PermissionDocument;
  readonly canWrite: boolean;
}

// Nothing can read a new table until a role is allowed to; this grants or withdraws the read, one role at a time.
export function AccessStep({ projectId, table, doc, canWrite }: Props) {
  const client = useQueryClient();
  const reading = rolesReading(doc, table);
  const [picked, setPicked] = useState<Record<string, boolean>>({});
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const checked = (role: string) => picked[role] ?? (reading.length === 0 ? role === 'anon' : reading.includes(role));
  const changes = ROLES.filter(({ role }) => checked(role) !== reading.includes(role));

  if (!table) {
    return <Link to={`/project/${projectId}?service=database&tab=data`} className="btn self-start">Open Data</Link>;
  }
  const save = async () => {
    setSaving(true);
    setError('');
    try {
      for (const { role } of changes) {
        const key = tableKey(table.schema, table.name);
        if (checked(role)) await putTablePermission(projectId, key, role, 'select', fullAccess('select'));
        else await deleteTablePermission(projectId, key, role, 'select');
      }
    } catch (err) {
      setError(apiErrorMessage(err, 'The access could not be saved'));
    } finally {
      await client.invalidateQueries({ queryKey: permissionsKey(projectId) });
      setSaving(false);
    }
  };
  return (
    <div className="flex flex-wrap items-center gap-2">
      {ROLES.map(({ role, label }) => (
        <label key={role} className="btn">
          <input type="checkbox" checked={checked(role)} disabled={!canWrite} onChange={(event) => setPicked({ ...picked, [role]: event.target.checked })} /> {label}
        </label>
      ))}
      {canWrite && <button type="button" className="pri" disabled={saving || changes.length === 0} onClick={() => void save()}>Save access</button>}
      {error && <p role="alert" className="basis-full text-xs text-bad-text">{error}</p>}
    </div>
  );
}


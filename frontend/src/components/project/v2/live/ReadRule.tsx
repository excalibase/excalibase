import { useState } from 'react';
import { useDeleteTablePermission, usePermissionDocument, useSaveTablePermission } from '../../../../hooks/usePermissions';
import { fullAccess } from '../../../../utils/permissionModel';
import { serverErrorMessage } from '../../../../utils/serverError';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { READERS_TEXT, ROLES_OF, readersOf, type Readers } from './readers';

type Choice = Exclude<Readers, 'custom'>;

// The read rule of one live collection. Rules that go are removed before any is
// added, so a change that stops half way leaves fewer readers, never more.
export function ReadRule({ projectId, table, name }: { readonly projectId: string; readonly table: string; readonly name: string }) {
  const doc = usePermissionDocument(projectId, true);
  const save = useSaveTablePermission(projectId);
  const remove = useDeleteTablePermission(projectId);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState('');

  if (doc.isError) return <span role="alert" className="text-xs text-bad-text">{serverErrorMessage(doc.error, 'The read rule could not be read')}</span>;
  if (!doc.data) return <span className="text-xs text-text-tertiary">Reading the rule…</span>;
  const current = readersOf(doc.data, table);
  const held = doc.data.tables.filter((entry) => entry.table === table && entry.select).map((entry) => entry.role);

  const apply = async (choice: Choice) => {
    setBusy(true);
    setFailure('');
    try {
      for (const role of held.filter((r) => !ROLES_OF[choice].includes(r))) await remove.mutateAsync({ table, role, operation: 'select' });
      for (const role of ROLES_OF[choice].filter((r) => !held.includes(r))) await save.mutateAsync({ table, role, operation: 'select', permission: fullAccess('select') });
    } catch (error) {
      setFailure(serverErrorMessage(error, 'The read rule was not saved'));
      void doc.refetch();
    } finally {
      setBusy(false);
      setAsking(false);
    }
  };

  return (
    <div className="space-y-1">
      <label className="flex flex-wrap items-center gap-2 text-xs text-text-secondary">
        Who can read
        <select className="inp" aria-label={`Who can read ${name}`} value={current} disabled={busy || current === 'custom'}
          onChange={(event) => (event.target.value === 'public' ? setAsking(true) : void apply(event.target.value as Choice))}>
          {(['nobody', 'users', 'public'] as const).map((value) => <option key={value} value={value}>{READERS_TEXT[value]}</option>)}
          {current === 'custom' && <option value="custom">{READERS_TEXT.custom}</option>}
        </select>
      </label>
      {current === 'nobody' && <p className="text-xs text-warn-text">No rule: browsers and signed-in users get nothing. Only a secret key reads it.</p>}
      {failure && <p role="alert" className="text-xs text-bad-text">{failure}</p>}
      <ConfirmModal open={asking} onClose={() => setAsking(false)} onConfirm={() => apply('public')} loading={busy} confirmLabel="Make public"
        title={`Let anyone read ${name}?`}
        message={`Anyone who has the public key, signed in or not, will read the declared fields of every document in ${name} and receive its changes.`} />
    </div>
  );
}

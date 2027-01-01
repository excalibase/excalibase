import type { Operation } from '../../../../api/permissions';
import { roleInWords, tableKey } from '../../../../utils/permissionModel';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { LABEL, operationWord, ruleKey, type AccessTable, type RuleChange } from './apiAccessModel';

// What a right saved by a tick covers.
const COVERS: Record<Operation, string> = {
  select: 'all rows and all columns',
  insert: 'any new row, all columns',
  update: 'all rows and all columns',
  delete: 'all rows',
};

interface Props {
  // The changes the save would make; null while nothing is asked.
  readonly asked: readonly RuleChange[] | null;
  readonly tables: readonly AccessTable[];
  readonly onClose: () => void;
  readonly onConfirm: () => Promise<unknown>;
  readonly onLimit: (table: AccessTable, role: string, operation: Operation) => void;
}

// A ticked right is saved without a row filter, also where there was one before, so each is named first (EXC-1616).
export function AllRowsQuestion({ asked, tables, onClose, onConfirm, onLimit }: Props) {
  const given = (asked ?? []).filter((change) => change.action === 'put');
  return (
    <ConfirmModal open={asked !== null} onClose={onClose} onConfirm={onConfirm} title="Allow all rows?" confirmLabel="Allow all rows" focusCancel
      message="These rights are saved without a row filter, a column limit or presets (values filled in for the user). If one was there before, it does not come back.">
      <ul className="space-y-1 text-sm text-text-primary">
        {given.map(({ table: key, role, operation }) => {
          const table = tables.find((t) => tableKey(t.schema, t.name) === key);
          const words = roleInWords(role);
          return (
            <li key={ruleKey(key, role, operation)}>
              <b>{table?.schema === 'public' ? table.name : key}</b> · {role}{words && ` (${words})`} · {LABEL[operation]}: {COVERS[operation]}.{' '}
              {table && (
                <button type="button" className="text-purple-400 hover:underline" aria-label={`Limit rows for ${role} ${operationWord(operation)} on ${table.name}`}
                  onClick={() => onLimit(table, role, operation)}>Limit rows</button>
              )}
            </li>
          );
        })}
      </ul>
    </ConfirmModal>
  );
}

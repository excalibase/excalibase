import { useState } from 'react';
import { ConfirmModal } from '../ui/ConfirmModal';
import { ApiImpactPanel } from './ApiImpactPanel';
import { useApiImpact } from '../../hooks/useApiImpact';
import type { SchemaChange } from '../../api/apiImpact';

export interface DropTarget {
  type: 'table' | 'column' | 'row';
  name: string;
  pkCol?: string;
}

interface Props {
  readonly projectId: string;
  readonly table: string;
  readonly target: DropTarget | null;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
  readonly loading: boolean;
}

function changeFor(target: DropTarget | null, table: string): SchemaChange | null {
  if (target?.type === 'table') return { op: 'drop_table', table: target.name };
  if (target?.type === 'column') return { op: 'drop_column', table, column: target.name };
  return null;
}

function titleOf(target: DropTarget | null): string {
  if (target?.type === 'table') return 'Drop Table';
  if (target?.type === 'column') return 'Drop Column';
  return 'Delete Row';
}

function messageOf(target: DropTarget | null): string {
  if (target?.type === 'table') return `Permanently delete "${target.name}" and all data?`;
  if (target?.type === 'column') return `Remove column "${target.name}"?`;
  return `Delete row with ${target?.pkCol}=${target?.name}?`;
}

const ACK_LABEL = {
  breaking: 'I understand this will break the fields and endpoints above',
  unchecked: 'I understand this has not been checked against my API',
} as const;

// DropConfirm confirms a drop. A table or column drop first asks what it would break for API clients: the
// answer is shown, and a change that breaks something, or could not be checked, needs one more tick.
export function DropConfirm(props: Props) {
  // A new target starts with no acknowledgement and its own check.
  const { target, table } = props;
  return <DropConfirmBody key={target ? `${table}/${target.type}/${target.name}` : 'closed'} {...props} />;
}

function DropConfirmBody({ projectId, table, target, onClose, onConfirm, loading }: Props) {
  const change = changeFor(target, table);
  const impact = useApiImpact(projectId, target ? (change ? [change] : null) : null);
  const [acknowledged, setAcknowledged] = useState(false);
  const asked = change !== null;
  const needsAck = asked && (impact.status === 'breaking' || impact.status === 'unchecked');
  const held = asked && (impact.status === 'checking' || (needsAck && !acknowledged));

  const close = () => {
    setAcknowledged(false);
    onClose();
  };

  return (
    <ConfirmModal
      open={!!target} onClose={close} onConfirm={onConfirm}
      title={titleOf(target)} message={messageOf(target)}
      confirmText={target?.type === 'table' ? target.name : undefined}
      confirmLabel={target?.type === 'row' ? 'Delete' : 'Drop'}
      destructive loading={loading} confirmDisabled={held}
    >
      {asked && <ApiImpactPanel status={impact.status} advice={impact.advice} />}
      {needsAck && (
        <label className="mt-3 flex items-start gap-2 text-xs text-text-secondary">
          <input type="checkbox" checked={acknowledged} onChange={(event) => setAcknowledged(event.target.checked)} className="mt-0.5" />
          <span>{ACK_LABEL[impact.status as keyof typeof ACK_LABEL]}</span>
        </label>
      )}
    </ConfirmModal>
  );
}

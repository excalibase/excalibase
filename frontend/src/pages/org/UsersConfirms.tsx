import type { OrgMember, PendingInvite } from '../../api/orgs';
import { ConfirmModal } from '../../components/ui/ConfirmModal';
import { ownerQuestion, type Loss } from './ownerLoss';

interface Props {
  readonly removing: OrgMember | null;
  readonly cancelling: PendingInvite | null;
  readonly onRemove: () => void;
  readonly onCancelInvite: () => void;
  readonly onCloseRemove: () => void;
  readonly onCloseCancel: () => void;
}

export function Points({ items }: { readonly items: readonly string[] }) {
  return (
    <ul className="list-disc space-y-1 pl-5 text-sm text-text-secondary">
      {items.map((item) => <li key={item}>{item}</li>)}
    </ul>
  );
}

// What the Users page asks before it takes something away.
export function UsersConfirms({ removing, cancelling, onRemove, onCancelInvite, onCloseRemove, onCloseCancel }: Props) {
  return (
    <>
      <ConfirmModal
        open={removing !== null}
        onClose={onCloseRemove}
        onConfirm={onRemove}
        title="Remove member"
        message={`Remove ${removing?.username ?? ''} from the organization? Their sign-in and own access keys stop working here at once. Secret keys and database passwords they may have copied keep working until you revoke the keys and reset the passwords.`}
        confirmLabel="Remove"
        destructive
      >
        {removing?.role === 'owner' && (
          <Points items={['Invites they sent will end.', 'Service account keys they made will be revoked if the account has any access here.']} />
        )}
      </ConfirmModal>
      <ConfirmModal
        open={cancelling !== null}
        onClose={onCloseCancel}
        onConfirm={onCancelInvite}
        title="Cancel invite"
        message={`Cancel the invite for ${cancelling?.email ?? ''}? The link in it stops working at once.`}
        confirmLabel="Cancel invite"
        destructive
      />
    </>
  );
}

interface OwnerProps {
  readonly question: { readonly member: OrgMember; readonly loss: Loss } | null;
  readonly showAccess: boolean;
  readonly onConfirm: () => void;
  readonly onClose: () => void;
}

// Asked before an Owner stops being one: the role box cannot undo it, and the server ends what reaches too far.
export function LowerOwnerConfirm({ question, showAccess, onConfirm, onClose }: OwnerProps) {
  const asked = question ? ownerQuestion(question.member, question.loss, showAccess) : null;
  return (
    <ConfirmModal
      open={asked !== null}
      onClose={onClose}
      onConfirm={onConfirm}
      title="Lower an owner"
      message={asked?.message ?? ''}
      confirmLabel={asked?.confirmLabel}
      destructive
      focusCancel
    >
      <Points items={asked?.points ?? []} />
    </ConfirmModal>
  );
}

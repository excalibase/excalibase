import type { OrgMember, PendingInvite } from '../../api/orgs';
import { ConfirmModal } from '../../components/ui/ConfirmModal';

interface Props {
  readonly removing: OrgMember | null;
  readonly cancelling: PendingInvite | null;
  readonly onRemove: () => void;
  readonly onCancelInvite: () => void;
  readonly onCloseRemove: () => void;
  readonly onCloseCancel: () => void;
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
      />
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

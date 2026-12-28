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

function Points({ items }: { readonly items: readonly string[] }) {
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

export interface Lowering {
  readonly member: OrgMember;
  readonly role: string;
}

interface LowerProps {
  readonly lowering: Lowering | null;
  // The policies of a person can be edited on this page, which is a second way to make them an Owner.
  readonly showAccess: boolean;
  readonly onConfirm: () => void;
  readonly onClose: () => void;
}

// Asked before an Owner is lowered: the role box cannot undo it, and the server ends what reaches too far.
export function LowerOwnerConfirm({ lowering, showAccess, onConfirm, onClose }: LowerProps) {
  const name = lowering?.member.username ?? '';
  const role = lowering ? lowering.role.charAt(0).toUpperCase() + lowering.role.slice(1) : '';
  const back = showAccess ? 'handing the organization over to them or Edit policies makes' : 'handing the organization over to them makes';
  return (
    <ConfirmModal
      open={lowering !== null}
      onClose={onClose}
      onConfirm={onConfirm}
      title="Lower an owner"
      message={`Lower ${name} from Owner to ${role}?`}
      confirmLabel={`Lower to ${role}`}
      destructive
      focusCancel
    >
      <Points items={[
        'Invites they sent and may no longer send will end.',
        'Service account keys they made that reach further than their new rights will be revoked.',
        'Raising them again brings neither back.',
        'Copied secret keys and database passwords keep working.',
        'Policies attached to them besides the role stay.',
        `This box cannot give Owner back. Only ${back} them an Owner again.`,
      ]} />
    </ConfirmModal>
  );
}

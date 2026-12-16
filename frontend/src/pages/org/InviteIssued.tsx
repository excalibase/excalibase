import { InviteLinkNotice } from '../../components/InviteLinkNotice';
import { useHoldSecret } from '../../hooks/useHoldSecret';

export interface IssuedInvite {
  readonly email: string;
  readonly link: string;
  readonly emailed: boolean;
}

// The one-time invite link. When the server also mailed it, the mail is a second copy and leaving is harmless;
// when it did not, this is the only copy, so the shell asks before the person leaves.
export function InviteIssued({ issued, onDone }: { readonly issued: IssuedInvite; readonly onDone: () => void }) {
  useHoldSecret('invite-link', !issued.emailed);
  return (
    <div className="flex flex-col gap-2">
      <InviteLinkNotice email={issued.email} link={issued.link} emailed={issued.emailed} />
      <div><button type="button" className="btn" onClick={onDone}>Done</button></div>
    </div>
  );
}

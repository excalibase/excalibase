import type { PendingInvite } from '../../api/orgs';
import { formatInstant, parseInstant } from '../../utils/instant';

function expiry(invite: PendingInvite): { text: string; late: boolean } {
  if (!invite.expiresAt || Number.isNaN(parseInstant(invite.expiresAt))) return { text: 'No expiry', late: false };
  const late = parseInstant(invite.expiresAt) < Date.now();
  const date = formatInstant(invite.expiresAt, 'date');
  return { text: late ? `Expired ${date}` : `Expires ${date}`, late };
}

interface Props {
  readonly invites: readonly PendingInvite[];
  // Given only to someone who may invite; takes a sent invite back.
  readonly onCancel?: (invite: PendingInvite) => void;
}

// Invites sent and not yet accepted. The server offers no resend: send a new invite instead.
export function PendingInvites({ invites, onCancel }: Props) {
  if (invites.length === 0) return null;
  return (
    <section aria-label="Pending invites" className="flex flex-col gap-2">
      <h3 className="text-sm font-semibold">Pending invites ({invites.length})</h3>
      <div className="overflow-x-auto rounded-lg border border-border-primary">
        <table className="w-full min-w-[40rem] border-collapse text-[13px]">
          <thead><tr className="bg-surface-card text-left text-text-secondary"><th className="px-3 py-2.5 font-medium">Pending invite</th><th className="px-3 py-2.5 font-medium">Role</th><th className="px-3 py-2.5 font-medium">Expires</th>{onCancel && <th className="px-3 py-2.5 font-medium"><span className="sr-only">Actions</span></th>}</tr></thead>
          <tbody>
            {invites.map((invite) => {
              const { text, late } = expiry(invite);
              return (
                <tr key={invite.id} className="border-t border-border-primary">
                  <td className="px-3 py-2.5">{invite.email}<div className="text-xs text-text-secondary">Waiting for the invite link to be used</div></td>
                  <td className="px-3 py-2.5"><span className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">{invite.role}</span></td>
                  <td className={`px-3 py-2.5 ${late ? 'text-bad-text' : ''}`}>{text}</td>
                  {onCancel && (
                    <td className="whitespace-nowrap px-3 py-2.5 text-right">
                      <button type="button" className="btn !min-h-8 !border-bad-border !px-2.5 !py-1 !text-bad-text" aria-label={`Cancel invite for ${invite.email}`} onClick={() => onCancel(invite)}>Cancel invite</button>
                    </td>
                  )}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <p className="text-xs text-text-secondary">An invite works once, for the email it was sent to, until it expires or is cancelled. Inviting the address again sends a fresh link and a new email.</p>
    </section>
  );
}

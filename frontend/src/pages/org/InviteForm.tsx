import { useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { inviteOrgMember } from '../../api/orgs';
import { serverErrorMessage } from '../../utils/serverError';
import { Field } from '../../components/services/v2/add/Field';
import { InviteIssued, type IssuedInvite } from './InviteIssued';
import { invitesKey, membersKey } from './useOrgMembers';

// Nobody joins an organization without accepting with their own verified address, so an invite is never an add: the
// server answers the same whether or not the address has an account.
const INVITE_HELP = 'The person joins when they accept the invite with their own verified address. They get an e-mail with a link to create an account or sign in; you also get the link, to send yourself.';

// Invite a person by email with a role. The one-time link the server returns is held on screen until Done.
export function InviteForm({ orgId }: { readonly orgId: string }) {
  const client = useQueryClient();
  const [email, setEmail] = useState('');
  const [role, setRole] = useState('developer');
  const [error, setError] = useState<string | null>(null);
  const [issued, setIssued] = useState<IssuedInvite | null>(null);
  // A fast double click lands twice before the first answer.
  const sending = useRef(false);

  const send = async (event: React.FormEvent) => {
    event.preventDefault();
    const address = email.trim();
    if (!address || sending.current) return;
    sending.current = true;
    setError(null);
    try {
      const result = await inviteOrgMember(orgId, address, role);
      setIssued(result.status === 'pending' && result.inviteLink ? { email: address, link: result.inviteLink, emailed: result.emailed === true } : null);
      setEmail('');
      // The invite went out; a list that fails to reload is a smaller problem.
      void client.invalidateQueries({ queryKey: membersKey(orgId) });
      void client.invalidateQueries({ queryKey: invitesKey(orgId) });
    } catch (err) {
      setError(serverErrorMessage(err, 'The invite was not sent'));
    } finally {
      sending.current = false;
    }
  };

  return (
    <>
      <form aria-label="Invite" onSubmit={(event) => { void send(event); }} className="flex flex-col gap-3 rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px]">
        <span className="text-sm font-semibold">Invite a user</span>
        <div className="flex flex-wrap items-end gap-3">
          <Field id="invite-email" label="Email" className="flex-[2_1_260px]" error={error ?? undefined} errorTestId="invite-error">
            <input id="invite-email" type="email" className="inp" placeholder="name@example.com" value={email} onChange={(e) => setEmail(e.target.value)} />
          </Field>
          <Field id="invite-role" label="Role" className="flex-[1_1_160px]">
            <select id="invite-role" className="inp" value={role} onChange={(e) => setRole(e.target.value)}>
              <option value="admin">Admin</option>
              <option value="developer">Developer</option>
              <option value="viewer">Viewer</option>
            </select>
          </Field>
          <button type="submit" className="pri" disabled={!email.trim()}>Send invite</button>
        </div>
        <p className="text-xs text-text-secondary">{INVITE_HELP}</p>
      </form>
      {issued && <InviteIssued issued={issued} onDone={() => setIssued(null)} />}
    </>
  );
}

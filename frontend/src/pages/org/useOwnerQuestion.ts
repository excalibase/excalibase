import { useState } from 'react';
import { attachMemberPolicy, detachMemberPolicy } from '../../api/iam';
import { listOrgMembers, updateOrgMemberRole, type OrgMember } from '../../api/orgs';
import type { PolicyPick } from '../../components/iam/AttachmentsPanel';
import { ownerLoss, type Loss } from './ownerLoss';
import type { useMemberChange } from './useMemberChange';

export interface OwnerQuestion {
  readonly member: OrgMember;
  readonly loss: Loss;
  // Sent once the person is read again and is still an Owner.
  readonly send: () => Promise<void>;
  // Said when the change fails and the server gives no reason.
  readonly fallback: string;
}

// Read again before the change: somebody else may have changed them while the question was open.
async function checkStillOwner(orgId: string, member: OrgMember) {
  let now: OrgMember | undefined;
  try {
    now = (await listOrgMembers(orgId)).find((m) => m.userId === member.userId);
  } catch {
    throw new Error(`Could not check that ${member.username} is still an Owner. Nothing was sent. Try again.`);
  }
  if (!now) throw new Error(`${member.username} is no longer in the organization. Nothing was sent.`);
  if (now.role !== 'owner') throw new Error(`${member.username} is no longer an Owner. Nothing was sent.`);
}

// Holds the one question asked before an Owner stops being one, from the role box or from Edit policies.
export function useOwnerQuestion(orgId: string, change: ReturnType<typeof useMemberChange>) {
  const [question, setQuestion] = useState<OwnerQuestion | null>(null);
  const pickRole = (member: OrgMember, role: string) => {
    const send = (seenRole: string) => updateOrgMemberRole(orgId, member.userId, role, seenRole);
    const fallback = 'The role was not changed.';
    if (member.role !== 'owner') void change.attempt(() => send(member.role), fallback);
    else setQuestion({ member, loss: { kind: 'lower', role }, send: () => send('owner'), fallback });
  };
  // True when the pick is held back for the question, so the panel must not send it itself.
  const holdPolicy = (member: OrgMember, pick: PolicyPick): boolean => {
    const loss = ownerLoss(member, pick);
    if (!loss) return false;
    const call = pick.verb === 'attach' ? attachMemberPolicy : detachMemberPolicy;
    const fallback = `The policy was not ${pick.verb}ed.`;
    setQuestion({ member, loss, send: () => call(orgId, member.userId, pick.change, 'owner'), fallback });
    return true;
  };
  const confirm = () => {
    if (!question) return;
    setQuestion(null);
    const { member, send, fallback } = question;
    void change.attempt(async () => { await checkStillOwner(orgId, member); await send(); }, fallback);
  };
  return { question, pickRole, holdPolicy, confirm, close: () => setQuestion(null) };
}

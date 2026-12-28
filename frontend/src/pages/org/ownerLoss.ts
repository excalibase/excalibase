import type { Attachment } from '../../api/iam';
import type { PolicyPick } from '../../components/iam/AttachmentsPanel';
import type { OrgMember } from '../../api/orgs';

// Each way this page can take the owner right from a person while they stay the one being edited, and what is
// asked before it. Removing them has its own question.
export type Loss =
  | { readonly kind: 'lower'; readonly role: string }
  | { readonly kind: 'detach'; readonly name: string }
  | { readonly kind: 'deny'; readonly name: string };

const OWNER_POLICY = 'OwnerAccess';
const LOWER_POLICIES: Readonly<Record<string, string>> = { AdminAccess: 'admin', DeveloperAccess: 'developer', ViewerAccess: 'viewer' };
const WHOLE_ORG = '*';

// The list of members may be older than what the panel has read, so what they hold counts too: the owner policy on
// the whole organization with no deny beside it.
function isOwner(member: OrgMember, held: readonly Attachment[]): boolean {
  if (member.role === 'owner') return true;
  return held.some((one) => one.policy === OWNER_POLICY && one.scope === WHOLE_ORG) && !held.some((one) => one.denyBearing);
}

// What an attach or a detach under Edit policies takes from an Owner, or null when it leaves them Owner.
export function ownerLoss(member: OrgMember, { verb, change, held, policy }: PolicyPick): Loss | null {
  if (!isOwner(member, held)) return null;
  const wholeOrg = change.scope === WHOLE_ORG;
  if (verb === 'detach') return wholeOrg && change.policy === OWNER_POLICY ? { kind: 'detach', name: change.policy } : null;
  const role = LOWER_POLICIES[change.policy];
  if (wholeOrg && role) return { kind: 'lower', role };
  // A deny beside the Owner role takes the role's place, at any scope.
  return policy?.denyBearing ? { kind: 'deny', name: policy.name } : null;
}

const capital = (word: string) => word.charAt(0).toUpperCase() + word.slice(1);

function asked(name: string, loss: Loss): { message: string; confirmLabel: string } {
  if (loss.kind === 'lower') return { message: `Lower ${name} from Owner to ${capital(loss.role)}?`, confirmLabel: `Lower to ${capital(loss.role)}` };
  if (loss.kind === 'detach') return { message: `Detach ${loss.name} from ${name}? They stop being an Owner.`, confirmLabel: 'Detach' };
  return { message: `Attach ${loss.name} to ${name}? They stop being an Owner.`, confirmLabel: 'Attach' };
}

// showAccess: the policies of a person can be edited on this page, which is a second way to make them an Owner.
function whatFollows(loss: Loss, showAccess: boolean): string[] {
  const ends = [
    'Invites they sent and may no longer send will end.',
    'Service account keys they made that reach further than their new rights will be revoked.',
    'Copied secret keys and database passwords keep working.',
  ];
  if (loss.kind === 'deny') return [...ends, 'Detaching it again makes them an Owner again, and brings neither back.'];
  const back = showAccess ? 'handing the organization over to them or Edit policies makes' : 'handing the organization over to them makes';
  const gone = 'If they hold no other policy, this takes them out of the organization, and only a new invite brings them back.';
  return [
    ...ends,
    'Raising them again brings neither back.',
    'Policies attached to them besides the role stay.',
    ...(loss.kind === 'detach' ? [gone] : []),
    `The role box cannot give Owner back. Only ${back} them an Owner again.`,
  ];
}

export function ownerQuestion(member: OrgMember, loss: Loss, showAccess: boolean) {
  return { ...asked(member.username, loss), points: whatFollows(loss, showAccess) };
}

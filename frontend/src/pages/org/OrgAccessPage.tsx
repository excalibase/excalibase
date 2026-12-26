import { PageHeader } from '../../components/ui/v2/PageParts';
import { TabStrip } from '../../components/ui/v2/TabStrip';
import { PoliciesSection } from '../../components/iam/PoliciesSection';
import { ServiceAccountsSection } from '../../components/iam/ServiceAccountsSection';
import { mayLeave } from '../../stores/held-secret';
import type { OrgAction } from '../../api/orgs';
import { UsersSection } from './UsersSection';

export type AccessSection = 'users' | 'accounts' | 'policies';

const ALL_TABS = [
  { key: 'users', label: 'Users' },
  { key: 'accounts', label: 'Service accounts' },
  { key: 'policies', label: 'Policies' },
] as const;

export const isAccessSection = (value: string | null): value is AccessSection => ALL_TABS.some((t) => t.key === value);

interface Props {
  readonly orgId: string;
  readonly orgName: string;
  readonly currentUserId: string | undefined;
  readonly accountableId: string;
  readonly can: (action: OrgAction) => boolean;
  // The server has said what the caller may do.
  readonly accessRead: boolean;
  // The caller may read and write policies: iam is on and they are an Owner or Admin.
  readonly showAccess: boolean;
  readonly section: AccessSection;
  readonly onSection: (section: AccessSection) => void;
}

// Access (IAM) of the board: people, service accounts and policies of one organization. The last two need the
// right to write policies; everyone else sees the people only, as the old Members tab did.
export function OrgAccessPage({ orgId, orgName, currentUserId, accountableId, can, accessRead, showAccess, section, onSection }: Props) {
  const active = showAccess ? section : 'users';
  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-[18px]" data-testid="org-access-page">
      <PageHeader title="Access (IAM)" description={`${orgName} · people and service accounts get policies, not only roles`} />
      {showAccess && <TabStrip label="Access sections" tabs={ALL_TABS} active={active} onSelect={(key) => { if (key === active || mayLeave()) onSection(key as AccessSection); }} />}
      {active === 'users' && <UsersSection orgId={orgId} currentUserId={currentUserId} accountableId={accountableId} can={can} accessRead={accessRead} showAccess={showAccess} />}
      {active === 'accounts' && <ServiceAccountsSection orgId={orgId} />}
      {active === 'policies' && <PoliciesSection orgId={orgId} />}
    </div>
  );
}

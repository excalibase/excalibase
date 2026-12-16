import { useQuery } from '@tanstack/react-query';
import { useParams, useSearchParams } from 'react-router-dom';
import { getOrg } from '../../api/orgs';
import { SkeletonCard } from '../../components/ui/Skeleton';
import { useOrgAccess } from '../../hooks/useOrgAccess';
import { useFeatureEnabled, useOrgLifecycle } from '../../hooks/useDeploymentMode';
import { useDocumentTitle } from '../../hooks/useDocumentTitle';
import { useAuthStore } from '../../stores/auth-store';
import { serverErrorMessage } from '../../utils/serverError';
import { isAccessSection, OrgAccessPage, type AccessSection } from './OrgAccessPage';
import { OrgProjects } from './OrgProjects';
import { OrgSettingsPage } from './OrgSettingsPage';

const titleOf = (tab: string | null): string => {
  if (tab === 'members' || tab === 'access') return 'Access (IAM)';
  return tab === 'settings' ? 'Organization settings' : 'Organization';
};

// The section a link asks for; an old ?tab=access link, which had no section, opens the policies.
function sectionOf(asked: string | null, tab: string): AccessSection {
  if (isAccessSection(asked)) return asked;
  return tab === 'access' ? 'policies' : 'users';
}

// An organization under studio_v2. The console's links open it by ?tab=: members is Access (IAM), settings is
// Organization settings, and an old ?tab=access link still lands on the policies. Anything else is its projects.
export function OrgV2Page() {
  const { orgId = '' } = useParams<{ orgId: string }>();
  const [params, setParams] = useSearchParams();
  const user = useAuthStore((s) => s.user);
  const org = useQuery({ queryKey: ['org', orgId], queryFn: () => getOrg(orgId), enabled: orgId !== '' });
  const { can } = useOrgAccess(orgId);
  const lifecycle = useOrgLifecycle();
  const iam = useFeatureEnabled('iam').enabled;
  const tab = params.get('tab');
  const showAccess = iam && can('iam:WritePolicy');
  useDocumentTitle(titleOf(tab));

  if (org.isError) {
    return <p data-testid="org-load-error" role="alert" className="py-16 text-center text-sm text-bad-text">{serverErrorMessage(org.error, 'The organization could not be loaded')}</p>;
  }
  if (!org.data) return <div className="mx-auto w-full max-w-3xl"><SkeletonCard /></div>;

  if (tab === 'members' || tab === 'access') {
    const asked = params.get('section');
    const section = sectionOf(asked, tab);
    return (
      <OrgAccessPage
        orgId={org.data.id} orgName={org.data.name} currentUserId={user?.id} can={can} showAccess={showAccess}
        section={section} onSection={(next) => setParams({ tab, section: next })}
      />
    );
  }
  if (tab === 'settings') {
    return (
      <OrgSettingsPage org={org.data} canUpdate={can('org:Update')} canDelete={can('org:Delete')}
        lifecycleOffered={lifecycle.offered} platformAdmin={user?.role === 'platform_admin'} />
    );
  }
  return <OrgProjects org={org.data} canCreate={can('project:Create')} />;
}

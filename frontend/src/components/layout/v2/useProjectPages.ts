import { useMemo } from 'react';
import { sectionLabel, visibleNavItems, visibleProjectNav, type NavCapabilities } from '../navigation';
import { useAppHostingEnabled, useFeatures, useFunctionsOffered, useSitesEnabled, useStorageOffered, type Feature } from '../../../hooks/useDeploymentMode';
import { useInstance } from '../../../hooks/useProvisioning';
import { useProjectIsDocumentDB } from '../../../hooks/useDocuments';
import { isMySQLProject } from '../../../utils/engine';
import { useAuthStore } from '../../../stores/auth-store';
import { useProjectRole } from '../../../hooks/useProjectRole';
import type { Stage } from '../../../utils/stage';

export interface Destination { key: string; label: string; to: string; external?: boolean; mark?: Stage }

// Pages of the project that is open: the leaf pages the project navigation itself shows, by the same rules.
export function projectPages(
  projectId: string | undefined,
  capabilities: NavCapabilities,
  documentDb: boolean,
  features: Partial<Record<Feature, boolean>>,
  canDevelop = true,
): Destination[] {
  if (!projectId) return [];
  const postgres = capabilities.postgres !== false;
  return visibleProjectNav(capabilities).flatMap((section) => {
    const pages = section.children
      ? visibleNavItems(section.children, documentDb, postgres, features, canDevelop)
      : [{ label: sectionLabel(section), to: section.to ?? '' }];
    return pages.map((page) => ({
      key: `${section.key}:${page.to}`,
      label: section.children ? `${sectionLabel(section)}: ${page.label}` : page.label,
      to: `/project/${projectId}/${page.to}`.replace(/\/$/, ''),
      mark: section.mark,
    }));
  });
}

// The pages of the open project, by the same rules the project navigation always used.
export function useProjectPages(projectId: string | undefined): Destination[] {
  const { enabled: appHosting } = useAppHostingEnabled();
  const { enabled: sites } = useSitesEnabled();
  const { offered: functions } = useFunctionsOffered();
  const { offered: storage } = useStorageOffered();
  const { data: project } = useInstance(projectId ?? '');
  const { data: documentDb = false } = useProjectIsDocumentDB(projectId ?? '');
  const features = useFeatures();
  const { canDevelop, canAdmin } = useProjectRole(projectId ?? '');
  const platformStaff = useAuthStore((s) => s.user?.role === 'platform_admin' || s.user?.role === 'platform_operator');
  return useMemo(
    () => projectPages(projectId, { appHosting, sites, postgres: !isMySQLProject(project), platformStaff, projectAdmin: canAdmin, functions, storage }, documentDb, features, canDevelop),
    [projectId, appHosting, sites, functions, storage, project, platformStaff, canAdmin, documentDb, features, canDevelop],
  );
}

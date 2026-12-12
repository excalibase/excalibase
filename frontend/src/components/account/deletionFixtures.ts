import type { DeletionPreview } from '../../api/accountDelete';

// Shared by the account-deletion tests: a preview with nothing blocking.
export const OPEN_PREVIEW: DeletionPreview = {
  soloOrgs: [{ id: 'org-solo', name: 'Side projects', otherMembers: 0 }],
  sharedOrgs: [],
  projects: [{ id: 'p-1', name: 'storefront', orgId: 'org-solo', status: 'ACTIVE', deletionProtection: false }],
  protectedProjects: [],
  unscheduledProjects: [],
  teamKeys: [],
  keys: [],
  suspended: false,
  lastAdmin: false,
  canDelete: true,
  graceDays: 7,
};

export const SHARED_ORG = { id: 'org-team', name: 'Acme team', otherMembers: 2 };

export const BLOCKED_PREVIEW: DeletionPreview = { ...OPEN_PREVIEW, sharedOrgs: [SHARED_ORG], canDelete: false };

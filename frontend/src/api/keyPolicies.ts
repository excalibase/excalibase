import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { listMyOrgs, type Org } from './orgs';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import { keyErrorText } from './accessKeys';

// Listing an org's policies is an Admin action, so only Admins and Owners are offered the picker.
const POLICY_ADMIN_ROLES = new Set(['admin', 'owner']);
const policiesPath = (orgId: string) => `/orgs/${encodeURIComponent(orgId)}/iam/policies/`;
const POLICIES_KEY = 'org-policies';

interface PolicyListing {
  policies: { id: string; name: string; managed: boolean }[];
}

export interface KeyPolicyOption {
  readonly id: string;
  readonly name: string;
  readonly orgId: string;
  readonly orgName: string;
}

export interface KeyPolicies {
  // The caller may pick a policy for a new key: the features are on and an org gives them the right.
  readonly offered: boolean;
  readonly loading: boolean;
  readonly failed: boolean;
  readonly options: readonly KeyPolicyOption[];
}

// Custom policies of the orgs the caller administers. A managed policy cannot be a key policy (the server answers 400).
export function useKeyPolicies(): KeyPolicies {
  const iam = useFeatureEnabled('iam');
  const enforced = useFeatureEnabled('iamenforce');
  const on = iam.enabled && enforced.enabled;
  const orgs = useQuery({ queryKey: ['my-orgs'], queryFn: listMyOrgs, staleTime: 60_000, enabled: on });
  const admin: Org[] = on ? (orgs.data ?? []).filter((org) => POLICY_ADMIN_ROLES.has(org.role ?? '')) : [];
  const lists = useQueries({
    queries: admin.map((org) => ({
      queryKey: [POLICIES_KEY, org.id],
      queryFn: async () => (await api.get<PolicyListing>(policiesPath(org.id))).data,
      staleTime: 30_000,
    })),
  });
  const options = lists.flatMap((list, index) =>
    (list.data?.policies ?? [])
      .filter((policy) => !policy.managed)
      .map((policy) => ({ id: policy.id, name: policy.name, orgId: admin[index].id, orgName: admin[index].name })));
  return {
    offered: on && admin.length > 0,
    loading: on && (orgs.isLoading || lists.some((list) => list.isLoading)),
    failed: orgs.isError || lists.some((list) => list.isError),
    options,
  };
}

export type PolicyDeleteFailure =
  | { readonly kind: 'in-use'; readonly keyIds: string[]; readonly message: string }
  | { readonly kind: 'failed'; readonly message: string };

interface ConflictBody {
  response?: { status?: number; data?: { error?: string; keyIds?: unknown } };
}

// A policy that active keys carry is refused with 409 and the IDs of those keys.
export function policyDeleteFailure(err: unknown): PolicyDeleteFailure {
  const message = keyErrorText(err, 'Could not delete the policy');
  const response = (err as ConflictBody)?.response;
  const ids = response?.data?.keyIds;
  if (response?.status === 409 && Array.isArray(ids) && ids.length > 0) {
    return { kind: 'in-use', keyIds: ids.filter((id): id is string => typeof id === 'string'), message };
  }
  return { kind: 'failed', message };
}

export function useDeletePolicy(orgId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (policyId: string) => {
      await api.delete(`${policiesPath(orgId)}${encodeURIComponent(policyId)}`);
    },
    onSuccess: () => client.invalidateQueries({ queryKey: [POLICIES_KEY, orgId] }),
  });
}

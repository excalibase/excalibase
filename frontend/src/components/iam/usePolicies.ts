import { useQuery } from '@tanstack/react-query';
import { listPolicies } from '../../api/iam';

export const policiesKey = (orgId: string) => ['iam-policies', orgId] as const;

// The built-in and custom policies of an org; the server answers a caller below Admin with 403, so the page
// that mounts this is shown only to Owners and Admins.
export function usePolicies(orgId: string) {
  return useQuery({ queryKey: policiesKey(orgId), queryFn: () => listPolicies(orgId) });
}

import { useQuery } from '@tanstack/react-query';
import { fetchApiImpact, impactOf, type ImpactStatus, type SchemaChange } from '../api/apiImpact';
import type { SqlFinding } from '../types/schema';

export interface ImpactReading {
  status: ImpactStatus;
  advice: SqlFinding[];
}

// useApiImpact asks what the planned changes would break for API clients while a dialog is open.
// A failed call is a check that could not be made: it never reads as safe.
export function useApiImpact(projectId: string, changes: SchemaChange[] | null): ImpactReading {
  const query = useQuery({
    queryKey: ['api-impact', projectId, changes],
    queryFn: () => fetchApiImpact(projectId, changes ?? []),
    enabled: changes !== null,
    retry: false,
    gcTime: 0,
    staleTime: 0,
  });
  if (changes === null) return { status: 'safe', advice: [] };
  if (query.isPending) return { status: 'checking', advice: [] };
  if (query.isError) return { status: 'unchecked', advice: [] };
  return impactOf(query.data);
}

import { useProjectCors } from '../api/projectCors';
import { useProjectEndpoint } from '../api/projectEndpoint';
import { useReadAddress } from '../api/readAddress';
import { useRefusedByRole } from './useProjectGate';

interface Asked {
  readonly database: boolean;
  readonly readAddress: boolean;
  readonly origins: boolean;
}

// Which of a page's cards the server refused for the caller's role, and whether it served any of them. They are the
// cards' own reads, so nothing is asked twice.
export function useRefusedParts(projectId: string, { database, readAddress, origins }: Asked): { parts: string[]; served: boolean } {
  const endpoint = useProjectEndpoint(database ? projectId : undefined);
  const reads = useReadAddress(projectId, readAddress);
  const cors = useProjectCors(origins ? projectId : '');
  const refused = [
    [useRefusedByRole(projectId, endpoint.error), 'the public port'],
    [useRefusedByRole(projectId, reads.error), 'the read-only address'],
    [useRefusedByRole(projectId, cors.error), 'allowed origins'],
  ] as const;
  return {
    parts: refused.filter(([isRefused]) => isRefused).map(([, part]) => part),
    served: endpoint.isSuccess || reads.isSuccess || cors.isSuccess,
  };
}

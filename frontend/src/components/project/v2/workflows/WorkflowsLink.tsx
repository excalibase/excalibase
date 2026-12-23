import { useFeatureEnabled } from '../../../../hooks/useDeploymentMode';
import { GuardedLink } from '../../../services/v2/GuardedLink';

// The project page's way to its workflows, where the installation has them (EXC-296).
export function WorkflowsLink({ projectId }: { readonly projectId: string }) {
  const { enabled } = useFeatureEnabled('workflows');
  if (!enabled) return null;
  return <GuardedLink className="btn" to={`/project/${projectId}/workflows`}>Workflows</GuardedLink>;
}

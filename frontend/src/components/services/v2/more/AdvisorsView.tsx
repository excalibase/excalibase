import { ADVISORS_NOTE, ProjectAdvisors } from '../../../advisors/ProjectAdvisors';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import type { DatabaseInstance } from '../../../../types';
import { EmptyView, ListLoading, ViewHead } from './MoreParts';

function Header({ actions }: { readonly actions: React.ReactNode }) {
  return <ViewHead title="Advisors" description={ADVISORS_NOTE} action={actions} />;
}

// The advisors name permission rules, so the server reads them for a Developer and above (EXC-902).
export function AdvisorsView({ project }: { readonly project: DatabaseInstance }) {
  const { canDevelop, isLoading } = useProjectRole(project.projectId);
  if (isLoading) return <ListLoading />;
  if (!canDevelop) return <EmptyView title="Advisors are for Developers and above.">Ask an Admin for the Developer role.</EmptyView>;
  return <ProjectAdvisors Header={Header} />;
}

import { GuardedLink } from '../services/v2/GuardedLink';
import { Boxes } from 'lucide-react';
import { containerOfDatabase, useProjectContainers, type ProjectContainer } from '../../api/projectContainers';
import { listedContainers } from '../../utils/deletionState';

export const containerPath = (container: ProjectContainer): string => `/projects/${container.id}`;

// The project containers of the caller, each linking to its page (EXC-943). Nothing while the flag is off or none exist.
export function ContainerLinks() {
  const containers = listedContainers(useProjectContainers().containers);
  if (containers.length === 0) return null;
  return (
    <section data-testid="container-links" aria-label="Project containers" className="flex flex-wrap items-center gap-2 text-sm">
      <span className="text-text-secondary">Project containers</span>
      {containers.map((container) => (
        <GuardedLink key={container.id} to={containerPath(container)} className="inline-flex items-center gap-1.5 rounded-lg border border-border-primary px-3 min-h-8 text-text-primary hover:bg-surface-hover">
          <Boxes className="w-3.5 h-3.5 text-purple-400" aria-hidden="true" /> {container.name}
        </GuardedLink>
      ))}
    </section>
  );
}

// A database's way back to the container that holds it; nothing when it sits in none or the flag is off.
export function ContainerBackLink({ databaseId, separated = false }: { readonly databaseId: string; readonly separated?: boolean }) {
  const { containers } = useProjectContainers();
  const container = containerOfDatabase(containers, databaseId);
  if (!container) return null;
  return (
    <>
      <GuardedLink to={containerPath(container)} data-testid="container-back-link" className="inline-flex items-center gap-1.5 text-sm text-text-secondary hover:text-text-primary">
        <Boxes className="w-3.5 h-3.5 text-purple-400" aria-hidden="true" /> {container.name}
      </GuardedLink>
      {separated && <span aria-hidden="true">/</span>}
    </>
  );
}

import { GuardedLink } from '../../services/v2/GuardedLink';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { useProjectPages } from './useProjectPages';
import { BetaMark } from '../../ui/v2/BetaMark';

// Every page of the project, as links: the phone's way into pages that have no card on the canvas.
export function ProjectPages() {
  const pages = useProjectPages(useRouteProjectId());
  return (
    <ul data-testid="project-pages" aria-label="Project pages" className="flex flex-col gap-0.5 p-2">
      {pages.map((page) => (
        <li key={page.key}>
          <GuardedLink to={page.to} className="block rounded-lg px-3 py-2.5 text-sm text-text-secondary hover:bg-surface-hover hover:text-text-primary">{page.label}{page.mark && <>{' '}<BetaMark stage={page.mark} /></>}</GuardedLink>
        </li>
      ))}
    </ul>
  );
}

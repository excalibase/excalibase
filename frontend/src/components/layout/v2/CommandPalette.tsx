import { useEffect, useMemo } from 'react';
import { useMatch, useNavigate } from 'react-router-dom';
import { Command } from 'cmdk';
import { mayLeave } from '../../../stores/held-secret';
import { BookOpen, Boxes, Database, Compass } from 'lucide-react';
import { useMyProjects, useCurrentOrg } from '../../../hooks/useMemberOrgs';
import { DOCS_LINKS, shellNav } from './navV2';
import { useProjectPages, type Destination } from './useProjectPages';
import { containerPath } from '../../containers/ContainerNav';
import { useProjectContainers } from '../../../api/projectContainers';
import { listedContainers, listedProjects } from '../../../utils/deletionState';
import { BetaMark } from '../../ui/v2/BetaMark';

const ITEM = 'flex items-center gap-2.5 px-3 py-2 rounded-lg text-sm text-text-secondary cursor-pointer data-[selected=true]:bg-purple-500/10 data-[selected=true]:text-purple-400';
const GROUP = '[&_[cmdk-group-heading]]:px-3 [&_[cmdk-group-heading]]:py-1.5 [&_[cmdk-group-heading]]:text-[10px] [&_[cmdk-group-heading]]:uppercase [&_[cmdk-group-heading]]:tracking-wider [&_[cmdk-group-heading]]:text-text-tertiary';

// ⌘K / Ctrl+K: searches the person's own projects and where they can go.
interface PaletteProps {
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  // The address names a project that cannot be shown: offer none of its pages.
  readonly noProject?: boolean;
}

export function CommandPalette({ open, onOpenChange, noProject = false }: PaletteProps) {
  const navigate = useNavigate();
  // Only /project/:id names a database. /projects/:id names a project container, which these pages know nothing of.
  const match = useMatch('/project/:projectId/*');
  const projectId = noProject ? undefined : match?.params.projectId;
  const { data: mine } = useMyProjects();
  const { org } = useCurrentOrg();
  const { containers: known } = useProjectContainers();
  const pages = useProjectPages(projectId);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === 'k' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        onOpenChange(true);
      } else if (e.key === 'Escape' && open) {
        onOpenChange(false);
      }
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [open, onOpenChange]);

  const destinations = useMemo<Destination[]>(() => {
    const { main, help } = shellNav(org?.id);
    return [...main, ...help].map((i) => ({ key: i.key, label: i.label, to: i.to, external: i.external }));
  }, [org?.id]);

  const go = (to: string, external?: boolean) => {
    if (!external && !mayLeave()) return;
    onOpenChange(false);
    if (external) window.open(to, '_blank', 'noopener');
    else navigate(to);
  };

  if (!open) return null;
  const projects = listedProjects(mine);
  const containers = listedContainers(known);

  return (
    <>
      <button type="button" aria-label="Close search" tabIndex={-1} onClick={() => onOpenChange(false)} className="fixed inset-0 z-[60] cursor-default border-0 bg-black/50 p-0" />
      <dialog open aria-modal="true" aria-label="Search" className="m-0 p-0 text-text-primary fixed left-1/2 top-[18vh] z-[61] w-[calc(100%-2rem)] max-w-lg -translate-x-1/2 overflow-hidden rounded-xl border border-border-primary bg-surface-card shadow-2xl">
        <Command label="Search">
      <Command.Input autoFocus placeholder="Search projects, pages and settings" className="w-full border-b border-border-primary bg-transparent px-4 py-3 text-sm text-text-primary outline-none placeholder:text-text-tertiary" />
      <Command.List className="max-h-80 overflow-y-auto p-2">
        <Command.Empty className="py-6 text-center text-sm text-text-tertiary">No results.</Command.Empty>
        {projects.length > 0 && (
          <Command.Group heading="Projects" className={GROUP}>
            {projects.map((p) => (
              <Command.Item key={p.projectId} value={`${p.projectName ?? ''} ${p.projectId}`} onSelect={() => go(`/project/${p.projectId}`)} className={ITEM}>
                <Database className="w-4 h-4" aria-hidden="true" />
                <span>{p.projectName?.trim() || p.projectId}</span>
                {p.projectName && <span className="ml-auto font-mono text-xs text-text-tertiary">{p.projectId}</span>}
              </Command.Item>
            ))}
          </Command.Group>
        )}
        {containers.length > 0 && (
          <Command.Group heading="Project containers" className={GROUP}>
            {containers.map((c) => (
              <Command.Item key={c.id} value={`container ${c.name} ${c.id}`} onSelect={() => go(containerPath(c))} className={ITEM}>
                <Boxes className="w-4 h-4" aria-hidden="true" />
                <span>{c.name}</span>
                <span className="ml-auto text-xs text-text-tertiary">Project container</span>
              </Command.Item>
            ))}
          </Command.Group>
        )}
        <Command.Group heading="Go to" className={GROUP}>
          {destinations.map((d) => (
            <Command.Item key={d.key} value={`go ${d.label}`} onSelect={() => go(d.to, d.external)} className={ITEM}>
              <Compass className="w-4 h-4" aria-hidden="true" /> {d.label}
            </Command.Item>
          ))}
        </Command.Group>
        <Command.Group heading="Docs" className={GROUP}>
          {DOCS_LINKS.map((d) => (
            <Command.Item key={d.key} value={`docs ${d.label}`} onSelect={() => go(d.to, true)} className={ITEM}>
              <BookOpen className="w-4 h-4" aria-hidden="true" /> {d.label}
            </Command.Item>
          ))}
        </Command.Group>
        {projectId && (
          <Command.Group heading="This project" className={GROUP}>
            {pages.map((d) => (
              <Command.Item key={d.key} value={`project ${d.label}`} onSelect={() => go(d.to)} className={ITEM}>
                <Compass className="w-4 h-4" aria-hidden="true" /> {d.label}
                {d.mark && <>{' '}<BetaMark stage={d.mark} /></>}
              </Command.Item>
            ))}
          </Command.Group>
        )}
      </Command.List>
        </Command>
      </dialog>
    </>
  );
}

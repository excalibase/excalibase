import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Outlet, useLocation } from 'react-router-dom';
import { ProjectPages } from './ProjectPages';
import { useDocumentTitle } from '../../../hooks/useDocumentTitle';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { TopBar } from './TopBar';
import { NoticeBar } from './NoticeBar';
import { CreditBanner } from './CreditBanner';
import { ProjectDiskBanner } from './ProjectDiskBanner';
import { RestoreInterruptedBanner } from '../../shared/RestoreInterrupted';
import { activeTab, ProjectCrumb, ProjectTabs } from './ProjectBar';
import { PROJECT_NAV, deriveSection, sectionLabel } from '../navigation';
import { MissingProject, useProjectMissing } from './MissingProject';
import { CommandPalette } from './CommandPalette';
import { MobileNavButton, NavDrawer, useIsPhone } from './MobileNav';

// A project's pages under the console top bar: Org / Project ▾, then the tabs.
// There is no side menu: services open in a panel on the canvas, the other pages are reached from the search (⌘K), and on a phone from the menu.
export function ProjectShell() {
  const projectId = useRouteProjectId();
  const missing = useProjectMissing(projectId);
  useDocumentTitle(projectId);
  const { pathname } = useLocation();
  const [searching, setSearching] = useState(false);
  const phone = useIsPhone();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const menuButton = useRef<HTMLButtonElement>(null);
  const drawerShown = phone && drawerOpen;
  useLayoutEffect(() => setDrawerOpen(false), [pathname, phone]);
  // Whichever way the drawer closes, focus lands on the menu button rather than on the page body.
  const wasShown = useRef(false);
  useEffect(() => {
    if (wasShown.current && !drawerShown && !searching) menuButton.current?.focus();
    wasShown.current = drawerShown;
  }, [drawerShown, searching]);
  const closeDrawer = () => setDrawerOpen(false);
  // The drawer makes everything behind it inert, the search included, so it closes first.
  // When it closes, focus goes back to the menu button if the drawer was open, else to whatever opened it.
  const searchOpener = useRef<HTMLElement | null>(null);
  const changeSearching = useCallback((open: boolean) => {
    if (open) {
      searchOpener.current = drawerShown ? menuButton.current : (document.activeElement as HTMLElement | null);
      setDrawerOpen(false);
    }
    setSearching(open);
  }, [drawerShown]);
  const wasSearching = useRef(false);
  useEffect(() => {
    if (wasSearching.current && !searching) searchOpener.current?.focus();
    wasSearching.current = searching;
  }, [searching]);
  // A page under no tab is named, since nothing else in the header says where it is.
  const section = PROJECT_NAV.find((s) => s.key === deriveSection(pathname));
  const sectionName = activeTab(pathname, projectId) === undefined && section ? sectionLabel(section) : undefined;
  const fullBleed = !phone && pathname.replace(/\/$/, '') === `/project/${projectId}`;
  let padding = 'p-6';
  if (phone) padding = 'p-4';
  else if (fullBleed) padding = 'p-0';
  // Nothing of a project the server does not show is drawn: no tabs, menu or breadcrumb that would imply it.
  if (missing) return <MissingProject />;
  return (
    <div data-testid="studio-shell" className="flex h-screen flex-col overflow-hidden bg-bg-primary">
      <TopBar left={<ProjectCrumb />} onSearch={() => changeSearching(true)} />
      <NoticeBar />
      <CreditBanner projectId={projectId} />
      <ProjectDiskBanner projectId={projectId} />
      <ProjectTabs leading={phone && (
        <MobileNavButton open={drawerShown} onToggle={() => setDrawerOpen((o) => !o)} buttonRef={menuButton} />
      )} />
      {phone && sectionName && (
        <p className="flex-shrink-0 truncate border-b border-border-primary bg-surface-card px-4 py-1 text-xs font-medium text-text-primary"><span>{sectionName}</span></p>
      )}
      <RestoreInterruptedBanner projectId={projectId} />
      <div className="flex min-h-0 flex-1">
        <main className={`min-w-0 flex-1 overflow-y-auto ${padding}`}><Outlet /></main>
      </div>
      {drawerShown && (
        <NavDrawer onClose={closeDrawer}>
          <ProjectPages />
        </NavDrawer>
      )}
      <CommandPalette open={searching} onOpenChange={changeSearching} />
    </div>
  );
}

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Outlet, useLocation } from 'react-router-dom';
import { IconRail } from '../IconRail';
import { SubNav } from '../SubNav';
import { deriveSection } from '../ProjectLayout';
import { PROJECT_NAV, sectionLabel } from '../navigation';
import { useDocumentTitle } from '../../../hooks/useDocumentTitle';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { TopBar } from './TopBar';
import { NoticeBar } from './NoticeBar';
import { ProjectCrumb, ProjectTabs } from './ProjectBar';
import { CommandPalette } from './CommandPalette';
import { MobileNavBar, NavDrawer, useIsPhone } from './MobileNav';

// A project's pages under the console top bar: Org / Project ▾, then the tabs.
// The deep navigation (icon rail and sub-navigation) stays, so no page loses its menu.
export function ProjectShell() {
  useDocumentTitle(useRouteProjectId());
  const { pathname } = useLocation();
  const [searching, setSearching] = useState(false);
  const [railSection, setRailSection] = useState(deriveSection(pathname));
  const section = deriveSection(pathname);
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
  const current = PROJECT_NAV.find((s) => s.key === section);
  const currentLabel = current ? sectionLabel(current, true) : 'Menu';
  const showSubNav = section && PROJECT_NAV.find((s) => s.key === section)?.children;
  return (
    <div data-testid="studio-shell" className="flex h-screen flex-col overflow-hidden bg-bg-primary">
      <TopBar left={<ProjectCrumb />} onSearch={() => changeSearching(true)} />
      <NoticeBar />
      <ProjectTabs />
      {phone && (
        <MobileNavBar open={drawerShown} label={currentLabel}
          onToggle={() => setDrawerOpen((o) => !o)} buttonRef={menuButton} />
      )}
      <div className="flex min-h-0 flex-1">
        {!phone && <IconRail v2Names activeSection={showSubNav ? section : railSection} onSectionClick={setRailSection} />}
        {!phone && showSubNav && section && <SubNav v2Names sectionKey={section} />}
        <main className={`min-w-0 flex-1 overflow-y-auto ${phone ? 'p-4' : 'p-6'}`}><Outlet /></main>
      </div>
      {drawerShown && (
        <NavDrawer onClose={closeDrawer}>
          <IconRail drawer v2Names activeSection={showSubNav ? section : railSection} onSectionClick={setRailSection} />
          {showSubNav && section && <SubNav drawer v2Names sectionKey={section} />}
        </NavDrawer>
      )}
      <CommandPalette open={searching} onOpenChange={changeSearching} />
    </div>
  );
}

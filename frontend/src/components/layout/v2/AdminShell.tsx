import { CircleHelp } from 'lucide-react';
import { Link, NavLink, Outlet } from 'react-router-dom';
import { AccountMenu } from './TopBar';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { DOCS_URL } from './navV2';
import { Brand } from '../../brand/Brand';

const LINK = 'rounded-md px-2.5 py-1.5 text-[13px] text-text-secondary hover:text-text-primary';

// The layout on the admin host: the operator header of the canvas, then the console's own sidebar and page.
// That host serves only the console's own API, so this shell reads nothing about organizations, projects or
// notices: no switcher, search, banners or customer links.
export function AdminShell() {
  const hostOn = useFeatureEnabled('hostmetrics').enabled;
  return (
    <div data-testid="admin-shell" className="flex h-screen flex-col overflow-hidden bg-bg-primary">
      <header className="flex flex-shrink-0 flex-wrap items-center gap-3 border-b border-warn-border bg-warn-header px-5 py-2.5 text-[13px]">
        <Link to="/" aria-label="Excalibase home" className="flex items-center gap-2 text-base font-semibold text-text-primary">
          <Brand name="Excalibase Admin" />
        </Link>
        <span className="rounded-full border border-warn-border px-2.5 py-0.5 text-xs text-warn-text">Operator view · every action is logged with a reason</span>
        <nav aria-label="Admin" className="ml-auto flex items-center gap-1">
          <NavLink to="/admin" end className={LINK}>Console</NavLink>
          {hostOn && <NavLink to="/admin/host" className={LINK}>Host</NavLink>}
          <a href={DOCS_URL} target="_blank" rel="noreferrer" aria-label="Help and docs" className="inline-flex min-h-9 min-w-9 items-center justify-center rounded-lg text-text-secondary hover:text-text-primary">
            <CircleHelp className="h-[18px] w-[18px]" aria-hidden="true" />
          </a>
          <AccountMenu customerPages={false} />
        </nav>
      </header>
      <main className="min-h-0 min-w-0 flex-1 overflow-y-auto"><Outlet /></main>
    </div>
  );
}

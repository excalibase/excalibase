import { Outlet } from 'react-router-dom';
import { TopBar } from './TopBar';
import { Item } from './SideNav';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { ADMIN_CONSOLE, ADMIN_HOST } from './navV2';

// The layout on the admin host. That host serves only the console's own API, so this shell reads
// nothing about organizations, projects or notices: no switcher, search, banners or customer links.
export function AdminShell() {
  const hostOn = useFeatureEnabled('hostmetrics').enabled;
  return (
    <div data-testid="admin-shell" className="flex h-screen flex-col overflow-hidden bg-bg-primary">
      <TopBar />
      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <nav aria-label="Main" className="flex w-full flex-shrink-0 flex-row items-center gap-0.5 overflow-x-auto border-b border-border-primary bg-surface-card px-2 py-2 md:w-56 md:flex-col md:items-stretch md:border-b-0 md:border-r md:py-3">
          <Item item={ADMIN_CONSOLE} />
          {hostOn && <Item item={ADMIN_HOST} />}
        </nav>
        <main className="min-w-0 flex-1 overflow-y-auto p-4 md:p-6"><Outlet /></main>
      </div>
    </div>
  );
}

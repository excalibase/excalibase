import { useEffect, useRef } from 'react';
import { NavLink, useLocation } from 'react-router-dom';
import { useIsPhone } from './MobileNav';
import { ExternalLink } from 'lucide-react';
import { cn } from '../../../utils/cn';
import { mayLeave } from '../../../stores/held-secret';
import { useAuthStore } from '../../../stores/auth-store';
import { useCurrentOrg } from '../../../hooks/useMemberOrgs';
import { useAdminRouteRule, useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { ADMIN_CONSOLE, ADMIN_HOST, PLATFORM_ADMIN_ROLES, shellNav, type ShellNavItem } from './navV2';

const LINK = 'flex flex-shrink-0 items-center whitespace-nowrap gap-2.5 px-3 py-2 rounded-lg text-sm font-medium transition-colors max-md:gap-1 max-md:px-2 max-md:text-[13px]';

export function Item({ item }: { readonly item: ShellNavItem }) {
  const Icon = item.icon;
  const location = useLocation();
  if (item.external) {
    return (
      <a href={item.to} target="_blank" rel="noreferrer" className={cn(LINK, 'text-text-secondary hover:bg-surface-hover hover:text-text-primary')}>
        <Icon className="w-[18px] h-[18px] max-md:hidden" aria-hidden="true" /> {item.label} <ExternalLink className="w-3 h-3 ml-auto" aria-hidden="true" />
      </a>
    );
  }
  // Two org pages share one path and differ by their tab, so they match on the whole address.
  const tabbed = item.to.includes('?');
  const isCurrent = (isActive: boolean) =>
    tabbed ? `${location.pathname}${location.search}` === item.to : isActive || (item.alsoOn !== undefined && location.pathname.startsWith(item.alsoOn));
  return (
    <NavLink to={item.to} end={item.to === '/'} onClick={(event) => { if (!mayLeave()) event.preventDefault(); }}
      className={({ isActive }) => cn(LINK, isCurrent(isActive) ? 'bg-purple-500/10 text-purple-400' : 'text-text-secondary hover:bg-surface-hover hover:text-text-primary')}>
      {({ isActive }) => (
        <>
          <Icon className="w-[18px] h-[18px] max-md:hidden" aria-hidden="true" /> <span data-current={isCurrent(isActive)}>{item.label}</span>
        </>
      )}
    </NavLink>
  );
}

// On a phone the menu is one row wider than the screen: it opens with the current page's link in the middle.
// `links` changes when links are added after the first load, which moves the current one.
function useCurrentInView(links: string) {
  const nav = useRef<HTMLElement>(null);
  const phone = useIsPhone();
  const { pathname, search } = useLocation();
  useEffect(() => {
    const menu = nav.current;
    const current = menu?.querySelector('[data-current="true"]')?.closest('a');
    if (!phone || !menu || !current) return;
    const box = menu.getBoundingClientRect();
    const link = current.getBoundingClientRect();
    menu.scrollLeft += link.left - box.left - (box.width - link.width) / 2;
  }, [phone, pathname, search, links]);
  return nav;
}

export function SideNav() {
  const role = useAuthStore((s) => s.user?.role);
  const { org } = useCurrentOrg();
  const { main, help } = shellNav(org?.id);
  // The console's links show only where its pages are served (EXC-757).
  const adminHere = useAdminRouteRule() === 'allowed';
  const isAdmin = role !== undefined && PLATFORM_ADMIN_ROLES.has(role) && adminHere;
  const hostOn = useFeatureEnabled('hostmetrics').enabled;
  const nav = useCurrentInView(`${org?.id}|${isAdmin}|${hostOn}`);
  return (
    <nav ref={nav} aria-label="Main" className="flex w-full flex-shrink-0 flex-row items-center gap-0.5 overflow-x-auto border-b border-border-primary bg-surface-card px-2 py-2 md:w-56 md:flex-col md:items-stretch md:overflow-x-visible md:border-b-0 md:border-r md:py-3">
      {main.map((item) => <Item key={item.key} item={item} />)}
      <hr className="my-2 hidden border-border-primary md:block" />
      {help.map((item) => <Item key={item.key} item={item} />)}
      {isAdmin && (
        <div className="md:mt-auto md:pt-3">
          <Item item={ADMIN_CONSOLE} />
          {hostOn && <Item item={ADMIN_HOST} />}
          <p className="hidden px-3 text-[11px] text-text-tertiary md:block">Platform admins only</p>
        </div>
      )}
    </nav>
  );
}

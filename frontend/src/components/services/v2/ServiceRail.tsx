import { useState } from 'react';
import { useIsPhone } from '../../layout/v2/MobileNav';
import type { To } from 'react-router-dom';
import type { ServiceRef } from './panelState';
import { ServiceItems } from './ServiceList';
import type { ProjectServices } from './useProjectServices';

const STORE_KEY = 'services-rail-collapsed';

function readCollapsed(): boolean {
  try {
    return localStorage.getItem(STORE_KEY) === '1';
  } catch {
    return false;
  }
}

interface ServiceRailProps {
  readonly projectId: string;
  readonly services: ProjectServices;
  readonly selected: ServiceRef | null;
  readonly to: (service: ServiceRef) => To;
}

// The services beside an open panel: 240 px of cards, or a column of icons.
// The choice is remembered on this browser.
export function ServiceRail({ projectId, services, selected, to }: ServiceRailProps) {
  const [stored, setCollapsed] = useState(readCollapsed);
  // Under the panel on a phone there is no room to put it beside: always the cards.
  const phone = useIsPhone();
  const collapsed = stored && !phone;
  const toggle = () => {
    const next = !stored;
    setCollapsed(next);
    try {
      localStorage.setItem(STORE_KEY, next ? '1' : '0');
    } catch {
      // a browser that refuses storage just forgets the choice
    }
  };
  return (
    <section aria-label="Services rail" className={`flex shrink-0 flex-col gap-3 border-b border-border-primary bg-bg-primary p-4 md:border-b-0 md:border-r ${collapsed ? 'md:w-14 items-center px-2' : 'md:w-60'}`}>
      <ul aria-label="Services" className={collapsed ? 'flex flex-col gap-2' : 'flex flex-col gap-2'}>
        <ServiceItems projectId={projectId} services={services} selected={selected} to={to} variant={collapsed ? 'icon' : 'rail'} />
      </ul>
      <button type="button" className="btn mt-auto hidden self-start md:inline-flex" aria-label={collapsed ? 'Expand services' : 'Collapse services'} onClick={toggle}>
        {collapsed ? '»' : '« Collapse'}
      </button>
    </section>
  );
}

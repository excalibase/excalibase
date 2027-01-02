import { Home, Database, Gauge, KeyRound, Users, Settings, BookOpen, ShieldCheck, Building2, Server, type LucideIcon } from 'lucide-react';

export interface ShellNavItem {
  key: string;
  label: string;
  icon: LucideIcon;
  to: string;
  external?: boolean;
  // Other paths that belong to this item, so it stays selected there (a project container page sits under Projects).
  alsoOn?: string;
}

export const DOCS_URL = 'https://excalibase.io/docs';

// Docs the palette can open; each is a page of the public documentation.
export const DOCS_LINKS: { key: string; label: string; to: string }[] = [
  { key: 'docs-home', label: 'Documentation', to: DOCS_URL },
  { key: 'docs-api', label: 'Documentation: GraphQL API', to: `${DOCS_URL}/graphql` },
  { key: 'docs-rest', label: 'Documentation: REST API', to: `${DOCS_URL}/rest` },
  { key: 'docs-auth', label: 'Documentation: Authentication', to: `${DOCS_URL}/auth` },
];

// The left navigation, in order. Status joins it once there is a status page to open. Org pages open the org the person is working in.
export function shellNav(orgId: string | undefined): { main: ShellNavItem[]; help: ShellNavItem[] } {
  const orgPage = (tab: string) => (orgId ? `/orgs/${orgId}?tab=${tab}` : '/orgs');
  const main: ShellNavItem[] = [
    { key: 'home', label: 'Home', icon: Home, to: '/' },
    { key: 'projects', label: 'Projects', icon: Database, to: '/instances', alsoOn: '/projects/' },
    { key: 'orgs', label: 'Organizations', icon: Building2, to: '/orgs' },
    { key: 'usage', label: 'Usage & credits', icon: Gauge, to: '/usage' },
    { key: 'tokens', label: 'Access keys', icon: KeyRound, to: '/account/tokens' },
    { key: 'members', label: 'Access (IAM)', icon: Users, to: orgPage('members') },
    { key: 'org-settings', label: 'Organization settings', icon: Settings, to: orgPage('settings') },
  ];
  const help: ShellNavItem[] = [{ key: 'docs', label: 'Docs', icon: BookOpen, to: DOCS_URL, external: true }];
  return { main, help };
}

export const ADMIN_CONSOLE: ShellNavItem = { key: 'admin', label: 'Admin console', icon: ShieldCheck, to: '/admin' };

// Host monitoring of a single-host install (EXC-670): shown to admins where the feature is on.
export const ADMIN_HOST: ShellNavItem = { key: 'admin-host', label: 'Host', icon: Server, to: '/admin/host' };

export const PLATFORM_ADMIN_ROLES = new Set(['platform_admin', 'platform_operator']);

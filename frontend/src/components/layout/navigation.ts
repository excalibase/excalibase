import {
  Home,
  Terminal,
  GitBranch,
  Database,
  Lock,
  Activity,
  Wrench,
  Settings,
  Table2,
  Code,
  Code2,
  Package,
  Users,
  Shield,
  KeyRound,
  BarChart2,
  Zap,
  Bell,
  HardDrive,
  Camera,
  ArrowUpDown,
  List,
  Hash,
  AlertTriangle,
  FileText,
  FolderOpen,
  FileJson,
  UserCog,
  Container,
  Globe,
  LayoutDashboard,
  Bot,
  Timer,
  Gauge,
  Workflow,
  type LucideIcon,
} from 'lucide-react';
import type { Feature } from '../../hooks/useDeploymentMode';

export interface NavItem {
  label: string;
  icon: LucideIcon;
  to: string;
  // Shown only for projects created with DocumentDB.
  documentDbOnly?: boolean;
  // Works only on a PostgreSQL database; hidden for MySQL projects (ADR 0041).
  postgresOnly?: boolean;
  // Hidden for MySQL projects, and this one line says why when it is opened.
  mysqlUnavailable?: string;
  // Shown only while this dark feature is on (EXC-554).
  feature?: Feature;
  // Shown only to a Developer and above; the server refuses a Viewer.
  developerOnly?: boolean;
}

export interface NavSection {
  key: string;
  label: string;
  icon: LucideIcon;
  to?: string;
  children?: NavItem[];
  // Shown only when the server reports the capability as enabled.
  requires?: keyof NavCapabilities;
  // Shown unless the server reports the capability as off, so an older server keeps the page.
  unlessOff?: keyof NavCapabilities;
  // Works only on a PostgreSQL database; hidden for MySQL projects (ADR 0041).
  postgresOnly?: boolean;
  // Shown to platform staff and to project admins and owners; the server refuses everyone else (EXC-761).
  adminOnly?: boolean;
}

export interface NavCapabilities {
  // The caller is platform staff (admin or operator).
  platformStaff?: boolean;
  // The caller is an Admin or Owner of the project's org, who may list the project's secret names.
  projectAdmin?: boolean;
  appHosting: boolean;
  // Static frontend hosting, only where the server reports it (EXC-353).
  sites?: boolean;
  // False for a MySQL project: the Postgres-only pages are not listed.
  postgres?: boolean;
  // False when the install runs no function runtime (EXC-965); unset keeps the page.
  functions?: boolean;
  // False when the install has no file storage; unset keeps the page.
  storage?: boolean;
  // Workflows, only where the server reports them (EXC-296).
  workflows?: boolean;
}

// Why a database page is not offered on a MySQL project (ADR 0041 decision 9).
const MYSQL_REASONS = {
  overview: 'The database overview reads Postgres metrics and logs; the project overview and Settings show this MySQL database.',
  extensions: 'MySQL has no extensions; its features ship built in.',
  roles: 'MySQL users are created and rotated by the platform.',
  rls: "CREATE POLICY is Postgres row-level security; on MySQL, API access is set in each table's permissions.",
  triggers: "Studio's trigger editor builds Postgres trigger functions; create MySQL triggers in the SQL editor.",
  types: 'MySQL has no user-defined types; ENUM and SET are column types.',
  documentDb: 'DocumentDB runs on Postgres.',
} as const;

export const PROJECT_NAV: NavSection[] = [
  { key: 'home', label: 'Overview', icon: Home, to: '' },
  { key: 'sql', label: 'SQL Editor', icon: Terminal, to: 'sql' },
  { key: 'schema', label: 'Schema', icon: GitBranch, to: 'schema' },
  {
    key: 'database',
    label: 'Databases',
    icon: Database,
    children: [
      { label: 'Overview', icon: LayoutDashboard, to: 'database/overview', mysqlUnavailable: MYSQL_REASONS.overview },
      { label: 'Tables', icon: Table2, to: 'database/tables' },
      { label: 'Functions', icon: Code, to: 'database/functions' },
      { label: 'Extensions', icon: Package, to: 'database/extensions', mysqlUnavailable: MYSQL_REASONS.extensions },
      { label: 'Roles', icon: Users, to: 'database/roles', mysqlUnavailable: MYSQL_REASONS.roles },
      { label: 'RLS Policies', icon: Shield, to: 'database/rls', mysqlUnavailable: MYSQL_REASONS.rls },
      { label: 'Triggers', icon: Zap, to: 'database/triggers', mysqlUnavailable: MYSQL_REASONS.triggers },
      { label: 'Indexes', icon: List, to: 'database/indexes' },
      { label: 'Types', icon: Hash, to: 'database/types', mysqlUnavailable: MYSQL_REASONS.types },
      { label: 'Advisors', icon: AlertTriangle, to: 'database/advisors', developerOnly: true },
      { label: 'Documents', icon: FileJson, to: 'database/documents', documentDbOnly: true, mysqlUnavailable: MYSQL_REASONS.documentDb },
      { label: 'Mongo Users', icon: UserCog, to: 'database/mongo-users', documentDbOnly: true, mysqlUnavailable: MYSQL_REASONS.documentDb },
    ],
  },
  { key: 'containers', label: 'Containers', icon: Container, to: 'containers', requires: 'appHosting' },
  { key: 'sites', label: 'Sites', icon: Globe, to: 'sites', requires: 'sites' },
  {
    key: 'auth',
    postgresOnly: true,
    label: 'Authentication',
    icon: Lock,
    children: [
      { label: 'Users', icon: Users, to: 'auth/users' },
      { label: 'Settings', icon: Settings, to: 'auth/settings' },
    ],
  },
  { key: 'edge-functions', label: 'Edge Functions', icon: Code2, to: 'edge-functions', unlessOff: 'functions' },
  { key: 'workflows', label: 'Workflows', icon: Workflow, to: 'workflows', requires: 'workflows' },
  // Temporarily hidden — pending integration with excalibase-rest/watcher/serverless
  // { key: 'api', label: 'API', icon: Globe, to: 'api' },
  // { key: 'realtime', label: 'Realtime', icon: Radio, to: 'realtime' },
  { key: 'storage', label: 'Storage', icon: FolderOpen, to: 'storage', unlessOff: 'storage' },
  { key: 'api-keys', label: 'API Keys', icon: KeyRound, to: 'api-keys', postgresOnly: true },
  { key: 'ai-tools', label: 'AI Tools', icon: Bot, to: 'ai-tools' },
  {
    key: 'monitoring',
    label: 'Monitoring',
    icon: Activity,
    children: [
      // MySQL projects get logs and CPU/memory too (EXC-653).
      { label: 'Metrics', icon: BarChart2, to: 'monitoring/metrics' },
      { label: 'Performance', icon: Zap, to: 'monitoring/performance', postgresOnly: true },
      { label: 'Alerts', icon: Bell, to: 'monitoring/alerts' },
      { label: 'Logs', icon: FileText, to: 'monitoring/logs' },
      { label: 'Slow queries', icon: Timer, to: 'monitoring/slow-queries' },
      { label: 'Running queries', icon: Activity, to: 'monitoring/activity', postgresOnly: true },
      { label: 'Requests', icon: Gauge, to: 'monitoring/requests' },
    ],
  },
  {
    key: 'operations',
    label: 'Operations',
    icon: Wrench,
    children: [
      // MySQL projects are backed up and restored too (EXC-586).
      { label: 'Backups', icon: HardDrive, to: 'operations/backups' },
      { label: 'Snapshots', icon: Camera, to: 'operations/snapshots', postgresOnly: true },
      { label: 'Migrations', icon: ArrowUpDown, to: 'operations/migrations', postgresOnly: true },
    ],
  },
  { key: 'vault', label: 'Vault', icon: KeyRound, to: 'vault', adminOnly: true },
  { key: 'settings', label: 'Settings', icon: Settings, to: 'settings' },
];

// What the console calls a section whose name differs from the one in PROJECT_NAV.
const SECTION_NAMES: Readonly<Record<string, string>> = { database: 'Database', containers: 'Apps', vault: 'Secrets' };

export const sectionLabel = (section: Pick<NavSection, 'key' | 'label'>): string => SECTION_NAMES[section.key] ?? section.label;

export function visibleNavItems(
  items: readonly NavItem[],
  documentDb: boolean,
  postgres = true,
  features: Partial<Record<Feature, boolean>> = {},
  canDevelop = true,
): NavItem[] {
  return items.filter(
    (item) =>
      (!item.documentDbOnly || documentDb) &&
      (postgres || (!item.postgresOnly && !item.mysqlUnavailable)) &&
      (!item.feature || features[item.feature] === true) &&
      (!item.developerOnly || canDevelop)
  );
}

// The reason a page is hidden on MySQL, by its path below the project.
export function mysqlUnavailableReason(path: string): string | undefined {
  return PROJECT_NAV.flatMap((section) => section.children ?? []).find((item) => item.to === path)?.mysqlUnavailable;
}

export const visibleProjectNav = (capabilities: NavCapabilities): NavSection[] =>
  PROJECT_NAV.filter(
    (section) =>
      (!section.requires || capabilities[section.requires]) &&
      (!section.unlessOff || capabilities[section.unlessOff] !== false) &&
      (!section.postgresOnly || capabilities.postgres !== false) &&
      (!section.adminOnly || capabilities.platformStaff === true || capabilities.projectAdmin === true)
  );

// The section a project page belongs to, by its path; null for a page that is no section's child.
export function deriveSection(pathname: string): string | null {
  for (const section of PROJECT_NAV) {
    if (section.children?.some((c) => pathname.includes(`/${c.to.split('/')[0]}/`) || pathname.endsWith(`/${c.to}`))) {
      return section.key;
    }
  }
  return null;
}

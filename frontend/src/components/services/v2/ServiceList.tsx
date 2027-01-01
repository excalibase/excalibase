import { Fragment } from 'react';
import type { To } from 'react-router-dom';
import { Box, Code2, Database, FolderOpen, Globe, type LucideIcon } from 'lucide-react';
import { useDeploys, type App } from '../../../api/apps';
import { useSiteDeploys, type Site } from '../../../api/sites';
import { useRuntimeStatus } from '../../../hooks/useEdgeFunctions';
import { useTiers } from '../../../api/tiers';
import type { Bucket } from '../../../hooks/useStorage';
import type { DatabaseInstance } from '../../../types';
import { cn } from '../../../utils/cn';
import { databaseServiceStatus } from '../serviceStatus';
import { appCardDetail, appCardStatus, bucketCardDetail, databaseCardDetail, functionsCardDetail, functionsCardStatus, siteCardDetail, siteCardStatus, type CardStatus } from './cardStatus';
import { GuardedLink } from './GuardedLink';
import { BetaMark } from '../../ui/v2/BetaMark';
import { isMySQLProject } from '../../../utils/engine';
import { APPS_STAGE, FUNCTIONS_STAGE, MYSQL_STAGE, type Stage } from '../../../utils/stage';
import { serviceKey, type ServiceRef } from './panelState';
import type { ProjectServices } from './useProjectServices';

const POLL_MS = 5000;
// Enough history to tell whether an earlier deploy is still the one serving.
const DEPLOYS_READ = 5;

export type CardVariant = 'canvas' | 'rail' | 'icon';

interface CardProps {
  readonly icon: LucideIcon;
  readonly name: string;
  readonly detail: string;
  readonly mark?: Stage;
  readonly status?: CardStatus;
  readonly service: ServiceRef;
  readonly selected: boolean;
  readonly to: (service: ServiceRef) => To;
  readonly variant: CardVariant;
}

type ItemProps = Pick<CardProps, 'selected' | 'to' | 'variant'>;

const STATUS_TEXT: Record<CardStatus['tone'], string> = {
  success: 'text-ok-text',
  warning: 'text-warn-text',
  error: 'text-bad-text',
  progress: 'text-text-secondary',
  neutral: 'text-text-secondary',
};

const CARD_BASE = 'flex flex-col gap-2 border bg-surface-card text-text-primary transition-colors hover:bg-surface-hover';

function cardClass(variant: CardVariant, selected: boolean): string {
  if (variant === 'icon') {
    return cn('grid h-9 w-9 place-items-center rounded-lg border', selected ? 'border-purple-500 bg-surface-hover text-purple-400' : 'border-transparent text-text-secondary hover:bg-surface-hover');
  }
  if (variant === 'rail') {
    return cn(CARD_BASE, 'w-full rounded-[10px] p-3', selected ? 'border-2 border-purple-500 bg-surface-hover' : 'border-border-secondary');
  }
  return cn(CARD_BASE, 'h-24 w-60 rounded-xl p-3.5', selected ? 'border-purple-500 ring-1 ring-purple-500/50' : 'border-border-secondary');
}

// The narrow rail lets the stage mark take its own line rather than cut the version and size short.
const detailClass = (variant: CardVariant) => cn('flex min-w-0 items-center gap-1.5 text-xs text-text-tertiary', variant === 'rail' && 'flex-wrap');

function ServiceCard({ icon: Icon, name, detail, mark, status, service, selected, to, variant }: CardProps) {
  const link = (
    <GuardedLink to={to(service)} aria-current={selected ? 'true' : undefined} aria-label={variant === 'icon' ? name : undefined} title={variant === 'icon' ? name : undefined} className={cardClass(variant, selected)}>
      {variant === 'icon' ? (
        <Icon className="h-[18px] w-[18px]" aria-hidden="true" />
      ) : (
        <>
          <span className="flex items-center gap-2 text-sm font-semibold">
            <Icon className={cn('h-[18px] w-[18px]', service.kind === 'database' ? 'text-purple-400' : 'text-text-secondary')} aria-hidden="true" />
            <span className="truncate">{name}</span>
          </span>
          <span className={detailClass(variant)}>
            <span className="truncate">{detail}</span>
            {mark && <>{' '}<BetaMark stage={mark} /></>}
          </span>
          {status && <span className={cn('truncate text-xs', STATUS_TEXT[status.tone])}><span aria-hidden="true">● </span>{status.label}</span>}
        </>
      )}
    </GuardedLink>
  );
  return variant === 'canvas' ? link : <li>{link}</li>;
}

function DatabaseCard({ project, ...rest }: { readonly project: DatabaseInstance } & ItemProps) {
  const { data: tiers } = useTiers();
  const cpu = tiers?.find((tier) => tier.tier === project.tier)?.cpu;
  return <ServiceCard icon={Database} name="Database" detail={databaseCardDetail(project, cpu)} mark={isMySQLProject(project) ? MYSQL_STAGE.stage : undefined} status={databaseServiceStatus(project)} service={{ kind: 'database' }} {...rest} />;
}

function AppCard({ app, projectId, ...rest }: { readonly app: App; readonly projectId: string } & ItemProps) {
  const { data: deploys } = useDeploys(projectId, app.id, POLL_MS, DEPLOYS_READ);
  return <ServiceCard icon={Box} name={app.name} detail={appCardDetail(app)} mark={APPS_STAGE.stage} status={appCardStatus(app, deploys)} service={{ kind: 'app', id: app.id }} {...rest} />;
}

function SiteCard({ site, projectId, ...rest }: { readonly site: Site; readonly projectId: string } & ItemProps) {
  const { data: deploys } = useSiteDeploys(projectId, site.id);
  return <ServiceCard icon={Globe} name={site.name} detail={siteCardDetail(site)} status={siteCardStatus(site, deploys)} service={{ kind: 'site', id: site.id }} {...rest} />;
}

function FunctionsCard({ projectId, count, ...rest }: { readonly projectId: string; readonly count: number } & ItemProps) {
  const { data: runtime } = useRuntimeStatus(projectId);
  return <ServiceCard icon={Code2} name="Functions" detail={functionsCardDetail(count)} mark={FUNCTIONS_STAGE.stage} status={functionsCardStatus(runtime)} service={{ kind: 'functions' }} {...rest} />;
}

interface ItemsProps {
  readonly projectId: string;
  readonly services: ProjectServices;
  readonly selected: ServiceRef | null;
  readonly to: (service: ServiceRef) => To;
  readonly variant: CardVariant;
  // Canvas only: where each card sits, by service key.
  readonly place?: (key: string) => React.CSSProperties;
}

// The card of one service in the shape of the view: a canvas card, a rail card or an icon.
export function ServiceItems({ projectId, services, selected, to, variant, place }: ItemsProps) {
  const current = selected ? serviceKey(selected) : '';
  const item = (service: ServiceRef) => ({ selected: serviceKey(service) === current, to, variant });
  const wrap = (service: ServiceRef, node: React.ReactNode) =>
    variant === 'canvas' ? (
      <div key={serviceKey(service)} data-service={serviceKey(service)} className="absolute" style={place?.(serviceKey(service))}>{node}</div>
    ) : (
      <Fragment key={serviceKey(service)}>{node}</Fragment>
    );
  return (
    <>
      {services.database && wrap({ kind: 'database' }, <DatabaseCard project={services.database} {...item({ kind: 'database' })} />)}
      {services.apps.map((app) => wrap({ kind: 'app', id: app.id }, <AppCard app={app} projectId={projectId} {...item({ kind: 'app', id: app.id })} />))}
      {services.sites.map((site) => wrap({ kind: 'site', id: site.id }, <SiteCard site={site} projectId={projectId} {...item({ kind: 'site', id: site.id })} />))}
      {services.buckets.map((bucket: Bucket) => {
        const service: ServiceRef = { kind: 'storage', id: bucket.name };
        return wrap(service, <ServiceCard icon={FolderOpen} name={bucket.name} detail={bucketCardDetail(bucket)} service={service} {...item(service)} />);
      })}
      {services.functionsOffered && !services.functionsUnlisted && wrap({ kind: 'functions' }, <FunctionsCard projectId={projectId} count={services.functions.length} {...item({ kind: 'functions' })} />)}
    </>
  );
}

export function ServicesLoading() {
  return (
    <output className="flex flex-col gap-3 py-6" aria-label="Loading services">
      <span className="h-6 w-48 animate-pulse rounded-md bg-bg-tertiary" />
      <span className="h-24 w-60 animate-pulse rounded-xl bg-bg-tertiary" />
      <span className="h-24 w-60 animate-pulse rounded-xl bg-bg-tertiary" />
    </output>
  );
}

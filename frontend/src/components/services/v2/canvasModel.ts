import type { App } from '../../../api/apps';
import { serviceKey, type ServiceRef } from './panelState';
import type { ProjectServices } from './useProjectServices';

export const CARD_WIDTH = 240;
export const CARD_HEIGHT = 96;
const ROW_STEP = CARD_HEIGHT + 34;
const TOP = 80;
const COLUMN_X = [120, 560, 1000] as const;
export const CANVAS_WIDTH = 1300;

export interface CanvasNode {
  readonly key: string;
  readonly service: ServiceRef;
  readonly x: number;
  readonly y: number;
}

export interface CanvasEdge {
  readonly from: string;
  readonly to: string;
  readonly label: string;
}

const stack = (services: readonly ServiceRef[], column: number, top: number): CanvasNode[] =>
  services.map((service, row) => ({ key: serviceKey(service), service, x: COLUMN_X[column], y: top + row * ROW_STEP }));

// Apps and sites on the left, the database in the middle, buckets and functions on the right.
export function canvasNodes(services: ProjectServices): CanvasNode[] {
  const left: ServiceRef[] = [
    ...services.apps.map((app): ServiceRef => ({ kind: 'app', id: app.id })),
    ...services.sites.map((site): ServiceRef => ({ kind: 'site', id: site.id })),
  ];
  const right: ServiceRef[] = [
    ...services.buckets.map((bucket): ServiceRef => ({ kind: 'storage', id: bucket.name })),
    ...(services.functionsOffered && !services.functionsUnlisted ? [{ kind: 'functions' } as ServiceRef] : []),
  ];
  const leftHeight = Math.max(left.length, 1) * ROW_STEP - (ROW_STEP - CARD_HEIGHT);
  const middleTop = TOP + Math.max(0, (leftHeight - CARD_HEIGHT) / 2);
  return [
    ...stack(left, 0, TOP),
    ...(services.database ? stack([{ kind: 'database' }], 1, middleTop) : []),
    ...stack(right, 2, TOP),
  ];
}

const readsDatabase = (app: App): string | undefined => app.env?.find((v) => v.kind === 'reference')?.name;

// Lines show what a service uses, and only what the project's data says: an app that
// reads the database through a reference variable. Nothing else is drawn.
export function canvasEdges(services: ProjectServices): CanvasEdge[] {
  if (!services.database) return [];
  return services.apps.flatMap((app) => {
    const label = readsDatabase(app);
    return label === undefined ? [] : [{ from: serviceKey({ kind: 'app', id: app.id }), to: 'database', label }];
  });
}

export function canvasSize(nodes: readonly CanvasNode[]): { width: number; height: number } {
  const bottom = Math.max(0, ...nodes.map((n) => n.y + CARD_HEIGHT));
  return { width: CANVAS_WIDTH, height: bottom + 120 };
}

// Right edge of the source to left edge of the target, with one bend halfway.
export function edgePath(from: CanvasNode, to: CanvasNode): string {
  const x1 = from.x + CARD_WIDTH;
  const y1 = from.y + CARD_HEIGHT / 2;
  const y2 = to.y + CARD_HEIGHT / 2;
  const mid = x1 + (to.x - x1) / 2;
  return `M${x1} ${y1}H${mid}V${y2}H${to.x}`;
}

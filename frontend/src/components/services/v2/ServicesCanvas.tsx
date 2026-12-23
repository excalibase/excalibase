import { useMemo, useState } from 'react';
import type { To } from 'react-router-dom';
import { useIsPhone } from '../../layout/v2/MobileNav';
import { canvasEdges, canvasNodes, canvasSize, edgePath, CARD_HEIGHT } from './canvasModel';
import type { ServiceRef } from './panelState';
import { ServiceItems } from './ServiceList';
import type { ProjectServices } from './useProjectServices';

interface ServicesCanvasProps {
  readonly projectId: string;
  readonly services: ProjectServices;
  readonly to: (service: ServiceRef) => To;
}

const ZOOMS = [0.6, 0.8, 1, 1.25, 1.5] as const;
const FIT = 2;

// Cards sit at fixed places wider than a phone, which would open on empty canvas,
// so a phone gets the same cards as a list.
export function ServicesCanvas(props: ServicesCanvasProps) {
  return useIsPhone() ? <PhoneServices {...props} /> : <Canvas {...props} />;
}

function PhoneServices({ projectId, services, to }: ServicesCanvasProps) {
  return (
    <section aria-label="Services list" className="px-4 py-3">
      <ul aria-label="Services" className="flex flex-col gap-2">
        <ServiceItems projectId={projectId} services={services} selected={null} to={to} variant="rail" />
      </ul>
    </section>
  );
}

// Cards and the lines between them. A line is drawn only where the project's own data
// says one service uses another; click a card to open it in a side panel.
function Canvas({ projectId, services, to }: ServicesCanvasProps) {
  const [zoom, setZoom] = useState(FIT);
  const nodes = useMemo(() => canvasNodes(services), [services]);
  const edges = useMemo(() => canvasEdges(services), [services]);
  const size = canvasSize(nodes);
  const byKey = new Map(nodes.map((n) => [n.key, n]));
  const scale = ZOOMS[zoom];
  return (
    <section aria-label="Services canvas" className="relative flex min-h-[640px] flex-1 bg-bg-primary [background-image:radial-gradient(var(--border-primary)_1px,transparent_1px)] [background-size:20px_20px]">
      <div className="flex-1 overflow-auto">
        <div className="relative origin-top-left" style={{ width: size.width, height: size.height, transform: `scale(${scale})` }}>
          <svg aria-hidden="true" width={size.width} height={size.height} className="pointer-events-none absolute left-0 top-0" data-testid="canvas-edges">
            <defs>
              <marker id="canvas-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto-start-reverse">
                <path d="M0 0L10 5L0 10z" fill="#6b7387" />
              </marker>
            </defs>
            <g fill="none" stroke="#4a5266" strokeWidth="1.5" strokeDasharray="5 4" markerEnd="url(#canvas-arrow)">
              {edges.map((e) => {
                const from = byKey.get(e.from);
                const target = byKey.get(e.to);
                return from && target ? <path key={`${e.from}>${e.to}`} d={edgePath(from, target)} data-edge={`${e.from}>${e.to}`} /> : null;
              })}
            </g>
            <g fontSize="11" fill="#9aa1b2" fontFamily="ui-monospace, Menlo, monospace">
              {edges.map((e) => {
                const from = byKey.get(e.from);
                return from ? <text key={`${e.from}>${e.to}`} x={from.x + 252} y={from.y + CARD_HEIGHT / 2 - 8}>{e.label}</text> : null;
              })}
            </g>
          </svg>
          <ul aria-label="Services">
            <ServiceItems projectId={projectId} services={services} selected={null} to={to} variant="canvas"
              place={(key) => ({ left: byKey.get(key)?.x, top: byKey.get(key)?.y })} />
          </ul>
        </div>
      </div>
      <div className="absolute bottom-4 left-5 flex gap-1.5">
        <button type="button" className="btn" aria-label="Zoom out" disabled={zoom === 0} onClick={() => setZoom(zoom - 1)}>−</button>
        <button type="button" className="btn" aria-label="Zoom in" disabled={zoom === ZOOMS.length - 1} onClick={() => setZoom(zoom + 1)}>+</button>
        <button type="button" className="btn" onClick={() => setZoom(FIT)}>Fit</button>
      </div>
      <p className="absolute bottom-5 right-5 text-xs text-text-tertiary">Click a service to open it in a side panel. Lines show what each service uses.</p>
    </section>
  );
}

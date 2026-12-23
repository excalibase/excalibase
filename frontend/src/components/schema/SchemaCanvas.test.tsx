import { describe, test, expect, vi, afterEach } from 'vitest';
import { render } from '@testing-library/react';
import { SchemaCanvas } from './SchemaCanvas';

const flow = vi.fn();
vi.mock('@xyflow/react', async () => {
  const { useState } = await import('react');
  return {
    ReactFlow: (props: Record<string, unknown>) => { flow(props); return null; },
    Background: () => null,
    Controls: () => null,
    BackgroundVariant: { Dots: 'dots' },
    useNodesState: (initial: unknown) => { const [value] = useState(initial); return [value, vi.fn(), vi.fn()]; },
    useEdgesState: (initial: unknown) => { const [value] = useState(initial); return [value, vi.fn(), vi.fn()]; },
  };
});

const TABLES = [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }, { name: 'customers', schema: 'public', type: 'BASE TABLE', comment: null }];
const phone = (matches: boolean) => vi.spyOn(globalThis, 'matchMedia').mockImplementation(((query: string) => ({ matches, media: query, addEventListener: () => {}, removeEventListener: () => {} })) as never);
const draw = (positions: { tableName: string; positionX: number; positionY: number }[] = []) =>
  render(<SchemaCanvas tables={TABLES as never} columns={{}} relationships={[]} positions={positions as never} />);

afterEach(() => { vi.restoreAllMocks(); flow.mockClear(); });

describe('SchemaCanvas opening view', () => {
  test('a phone opens at full size on the first table, not fitted to the whole diagram', () => {
    phone(true);
    draw();
    expect(flow.mock.lastCall?.[0]).toMatchObject({ fitView: false, defaultViewport: { x: -34, y: -34, zoom: 1 } });
  });

  test('saved positions: the phone opens on the left-most, top-most table', () => {
    phone(true);
    draw([{ tableName: 'orders', positionX: 400, positionY: 100 }, { tableName: 'customers', positionX: 100, positionY: 300 }]);
    expect(flow.mock.lastCall?.[0]).toMatchObject({ defaultViewport: { x: -84, y: -84, zoom: 1 } });
  });

  test('on a phone the canvas is as tall as its box, so the zoom and fit buttons are not cut off', () => {
    phone(true);
    const { container } = draw();
    expect(container.firstElementChild).toHaveClass('max-md:h-full');
  });

  test('a wide window still fits the whole diagram', () => {
    phone(false);
    draw();
    expect(flow.mock.lastCall?.[0]).toMatchObject({ fitView: true });
    expect(flow.mock.lastCall?.[0].defaultViewport).toBeUndefined();
  });
});

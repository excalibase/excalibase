import { describe, expect, test } from 'vitest';
import { functionsLayout, headerRowLayout, splitLayout, tabBarLayout, tableBoxOverflow, tablesLayout } from './phoneLayout';

describe('tablesLayout', () => {
  test('flag off: the list stays beside the rows and nothing wraps', () => {
    const layout = tablesLayout(false);
    expect(layout.root).toBe('flex gap-4 h-[calc(100vh-220px)]');
    expect(layout.list).toBe('w-64');
    expect(layout.detail).toBe('');
    expect(layout.header).not.toContain('wrap');
    expect(layout.toolbar).not.toContain('wrap');
  });

  test('flag on: stacks below md, wraps the toolbar, keeps a usable height', () => {
    const layout = tablesLayout(true);
    expect(layout.root).toContain('flex-col');
    expect(layout.root).toContain('md:flex-row');
    expect(layout.list).toContain('w-full');
    expect(layout.list).toContain('md:w-64');
    expect(layout.detail).toContain('min-h-[50vh]');
    expect(layout.detail).toContain('md:min-h-0');
    expect(layout.header).toContain('flex-wrap');
    expect(layout.toolbar).toContain('flex-wrap');
  });
});

describe('tabBarLayout', () => {
  test('flag off: the bar carries its own rule and the tabs overlap it', () => {
    expect(tabBarLayout(false)).toEqual({ wrapper: undefined, bar: 'flex border-b border-border-primary px-4', tab: '-mb-px' });
  });

  test('flag on: the rule is on the wrapper, the scroller overlaps it and scrolls sideways only', () => {
    const layout = tabBarLayout(true);
    expect(layout.wrapper).toContain('border-b');
    expect(layout.bar).toContain('overflow-x-auto');
    expect(layout.bar).toContain('overflow-y-hidden');
    expect(layout.bar).toContain('-mb-px');
    expect(layout.bar).not.toContain('border-b');
    expect(layout.tab).toBe('flex-shrink-0');
  });
});

describe('tableBoxOverflow', () => {
  test('flag off: the box clips as it always did', () => {
    expect(tableBoxOverflow(false)).toBe('overflow-hidden');
  });

  test('flag on: the box scrolls sideways', () => {
    expect(tableBoxOverflow(true)).toBe('overflow-x-auto');
  });
});

describe('splitLayout', () => {
  test('flag off: side by side with a fixed side', () => {
    expect(splitLayout(false)).toEqual({ root: 'flex gap-6', side: 'w-64' });
  });

  test('flag on: stacked below md, side by side from md', () => {
    const layout = splitLayout(true);
    expect(layout.root).toContain('flex-col');
    expect(layout.root).toContain('md:flex-row');
    expect(layout.side).toContain('w-full');
    expect(layout.side).toContain('md:w-64');
  });
});

describe('headerRowLayout', () => {
  test('flag off: one row that never wraps', () => {
    expect(headerRowLayout(false)).toBe('flex items-center justify-between');
  });

  test('flag on: the row wraps with a gap', () => {
    expect(headerRowLayout(true)).toContain('flex-wrap');
    expect(headerRowLayout(true)).toContain('gap-3');
  });
});

describe('functionsLayout', () => {
  test('flag off: the list stays beside the detail at its fixed width', () => {
    expect(functionsLayout(false)).toEqual({ root: 'flex gap-4 h-[calc(100vh-220px)]', list: 'w-72 flex-shrink-0', detail: 'flex-1' });
  });

  test('flag on: stacked on a phone, side by side from md', () => {
    const layout = functionsLayout(true);
    expect(layout.root).toContain('flex-col');
    expect(layout.root).toContain('md:flex-row');
    expect(layout.list).toContain('w-full');
    expect(layout.detail).toContain('min-w-0');
  });
});

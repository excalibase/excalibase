import { renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { forgetPartsForTest, lazyPart } from '../utils/lazyPart';
import { useLoadPartsWhenIdle } from './useLoadPartsWhenIdle';

describe('useLoadPartsWhenIdle', () => {
  const load = vi.fn(() => Promise.resolve(() => null));
  const connection = (value: unknown) => vi.stubGlobal('navigator', { connection: value });

  beforeEach(() => {
    forgetPartsForTest();
    load.mockClear();
    lazyPart(load);
    vi.stubGlobal('requestIdleCallback', (done: () => void) => done());
  });
  afterEach(() => vi.unstubAllGlobals());

  const drawn = async (value = true) => {
    renderHook(() => useLoadPartsWhenIdle(value));
    await new Promise((done) => setTimeout(done, 0));
  };

  test.each([
    ['a browser that says nothing about its connection', undefined],
    ['a fast connection', { saveData: false, effectiveType: '4g' }],
    ['a 3g connection', { effectiveType: '3g' }],
  ])('fetches the parts on %s', async (_, value) => {
    connection(value);
    await drawn();
    expect(load).toHaveBeenCalledTimes(1);
  });

  test.each([
    ['asks to save data', { saveData: true, effectiveType: '4g' }],
    ['is 2g', { saveData: false, effectiveType: '2g' }],
    ['is slower than 2g', { effectiveType: 'slow-2g' }],
  ])('fetches nothing nobody asked for when the connection %s', async (_, value) => {
    connection(value);
    await drawn();
    expect(load).not.toHaveBeenCalled();
  });

  test('fetches nothing before the page has drawn', async () => {
    await drawn(false);
    expect(load).not.toHaveBeenCalled();
  });
});

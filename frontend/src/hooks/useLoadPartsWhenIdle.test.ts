import { StrictMode } from 'react';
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

  describe('while a file is on its way', () => {
    const settle = () => new Promise((done) => setTimeout(done, 0));
    const next = vi.fn(() => Promise.resolve(() => null));
    const held = vi.fn<() => Promise<() => null>>();
    let arrive = (): void => undefined;

    beforeEach(() => {
      connection(undefined);
      forgetPartsForTest();
      next.mockClear();
      held.mockReset().mockImplementation(() => new Promise((done) => { arrive = () => done(() => null); }));
      lazyPart(held);
      lazyPart(next);
    });
    const open = async (wrapper?: typeof StrictMode) => {
      const page = renderHook(({ drawn: shown }) => useLoadPartsWhenIdle(shown), { initialProps: { drawn: true }, wrapper });
      await settle();
      return page;
    };
    const arrives = async () => {
      arrive();
      await settle();
    };

    test('a page that is left asks for no further file and no idle moment', async () => {
      const idle = vi.fn((done: () => void) => done());
      vi.stubGlobal('requestIdleCallback', idle);
      const page = await open();
      page.unmount();
      await arrives();
      expect(held).toHaveBeenCalledTimes(1);
      expect(idle).toHaveBeenCalledTimes(1);
      expect(next).not.toHaveBeenCalled();
    });

    test.each([['', undefined], [' in strict mode', StrictMode]])('a page that stays gets every file%s', async (_, wrapper) => {
      await open(wrapper);
      await arrives();
      expect(held).toHaveBeenCalledTimes(1);
      expect(next).toHaveBeenCalledTimes(1);
    });

    test('a page that stays gets every file although an error shows meanwhile', async () => {
      const page = await open();
      page.rerender({ drawn: false });
      await arrives();
      expect(next).toHaveBeenCalledTimes(1);
    });

    test('a page left and opened again gets every file, each once', async () => {
      const page = await open();
      page.unmount();
      await open();
      await arrives();
      expect(held).toHaveBeenCalledTimes(1);
      expect(next).toHaveBeenCalledTimes(1);
    });
  });
});

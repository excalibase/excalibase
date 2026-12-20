import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { useJustOpened, JUST_OPENED_MS } from './useJustOpened';

describe('useJustOpened', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  test('a port that was open already is not new', () => {
    expect(renderHook(() => useJustOpened(false)).result.current).toBe(false);
  });

  test('it holds for the window after opening, then ends', () => {
    const { result, rerender } = renderHook(({ opened }) => useJustOpened(opened), { initialProps: { opened: false } });
    rerender({ opened: true });
    expect(result.current).toBe(true);
    act(() => void vi.advanceTimersByTime(JUST_OPENED_MS - 1));
    expect(result.current).toBe(true);
    act(() => void vi.advanceTimersByTime(1));
    expect(result.current).toBe(false);
  });

  test('closing ends it at once, and opening again starts a new window', () => {
    const { result, rerender } = renderHook(({ opened }) => useJustOpened(opened), { initialProps: { opened: true } });
    rerender({ opened: false });
    expect(result.current).toBe(false);
    rerender({ opened: true });
    expect(result.current).toBe(true);
  });
});

import { describe, expect, test, vi, beforeEach, afterEach } from 'vitest';
import { renderHook } from '@testing-library/react';
import { useHoldSecret } from './useHoldSecret';
import { mayLeave, useHeldSecret } from '../stores/held-secret';

beforeEach(() => useHeldSecret.setState({ holders: [] }));
afterEach(() => vi.restoreAllMocks());

describe('useHoldSecret', () => {
  test('holds while a secret is shown and lets go when it is gone', () => {
    const { rerender, unmount } = renderHook(({ held }) => useHoldSecret('key', held), { initialProps: { held: true } });
    expect(useHeldSecret.getState().holders).toEqual(['key']);
    rerender({ held: false });
    expect(useHeldSecret.getState().holders).toEqual([]);
    rerender({ held: true });
    unmount();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('leaving asks first while held, and not otherwise', () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    expect(mayLeave()).toBe(true);
    expect(confirm).not.toHaveBeenCalled();
    renderHook(() => useHoldSecret('key', true));
    expect(mayLeave()).toBe(false);
    expect(confirm).toHaveBeenCalledOnce();
  });

  test('closing or reloading the tab is warned about only while held', () => {
    const { rerender } = renderHook(({ held }) => useHoldSecret('key', held), { initialProps: { held: true } });
    const during = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(during);
    expect(during.defaultPrevented).toBe(true);
    rerender({ held: false });
    const after = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(after);
    expect(after.defaultPrevented).toBe(false);
  });
});

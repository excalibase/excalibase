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

describe('browser Back and forward while held', () => {
  const pop = (idx: number) => {
    window.history.replaceState({ idx }, '');
    const event = new PopStateEvent('popstate', { state: { idx } });
    const reached = vi.fn();
    window.addEventListener('popstate', reached);
    window.dispatchEvent(event);
    window.removeEventListener('popstate', reached);
    return reached;
  };

  test('asks first, and a refusal keeps the page by hiding the move from the router', () => {
    window.history.replaceState({ idx: 2 }, '');
    const go = vi.spyOn(window.history, 'go').mockImplementation(() => {});
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    renderHook(() => useHoldSecret('key', true));
    const reached = pop(1);
    expect(confirm).toHaveBeenCalledOnce();
    expect(reached).not.toHaveBeenCalled();
    expect(go).toHaveBeenCalledWith(1);
    // The pop that undoes the move is not shown to the router either, and asks nothing.
    expect(pop(2)).not.toHaveBeenCalled();
    expect(confirm).toHaveBeenCalledOnce();
  });

  test('lets the move through once the person confirms', () => {
    window.history.replaceState({ idx: 2 }, '');
    const go = vi.spyOn(window.history, 'go').mockImplementation(() => {});
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    renderHook(() => useHoldSecret('key', true));
    expect(pop(1)).toHaveBeenCalledOnce();
    expect(go).not.toHaveBeenCalled();
  });

  test('says nothing when no secret is held', () => {
    const confirm = vi.spyOn(window, 'confirm');
    const { unmount } = renderHook(() => useHoldSecret('key', true));
    unmount();
    expect(pop(0)).toHaveBeenCalledOnce();
    expect(confirm).not.toHaveBeenCalled();
  });

  test('two holders ask once', () => {
    window.history.replaceState({ idx: 2 }, '');
    vi.spyOn(window.history, 'go').mockImplementation(() => {});
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    renderHook(() => { useHoldSecret('a', true); useHoldSecret('b', true); });
    pop(1);
    expect(confirm).toHaveBeenCalledOnce();
  });
});

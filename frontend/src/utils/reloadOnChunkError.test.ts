import { beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { installChunkErrorReload, CHUNK_RELOAD_KEY, CHUNK_RELOAD_WINDOW_MS } from './reloadOnChunkError';

function fire(win: Window) {
  const event = new Event('vite:preloadError', { cancelable: true });
  win.dispatchEvent(event);
  return event;
}

describe('installChunkErrorReload', () => {
  let reload: Mock<() => void>;
  let now: number;

  beforeEach(() => {
    sessionStorage.clear();
    reload = vi.fn<() => void>();
    now = 1_000_000;
  });

  function install() {
    return installChunkErrorReload({ win: window, storage: sessionStorage, reload, now: () => now });
  }

  it('reloads the page when a dynamic import fails', () => {
    const off = install();
    const event = fire(window);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(event.defaultPrevented).toBe(true);
    off();
  });

  it('reloads only once: a second failure right after the reload is left to the error boundary', () => {
    const off = install();
    fire(window);
    const second = fire(window);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(second.defaultPrevented).toBe(false);
    off();
  });

  it('may reload again once the window has passed (a later deploy in the same tab)', () => {
    const off = install();
    fire(window);
    now += CHUNK_RELOAD_WINDOW_MS + 1;
    fire(window);
    expect(reload).toHaveBeenCalledTimes(2);
    off();
  });

  it('does not reload when no import failed', () => {
    const off = install();
    expect(reload).not.toHaveBeenCalled();
    expect(sessionStorage.getItem(CHUNK_RELOAD_KEY)).toBeNull();
    off();
  });

  it('still reloads when session storage is unavailable, but cannot loop: it stops after one', () => {
    const broken = { getItem: () => { throw new Error('denied'); }, setItem: () => { throw new Error('denied'); } } as unknown as Storage;
    const off = installChunkErrorReload({ win: window, storage: broken, reload, now: () => now });
    fire(window);
    fire(window);
    expect(reload).toHaveBeenCalledTimes(1);
    off();
  });

  it('never reloads while something would be lost, and lets the error be shown instead', () => {
    let unsafe = true;
    const off = installChunkErrorReload({ win: window, storage: sessionStorage, reload, now: () => now, mustNotReload: () => unsafe });
    const event = fire(window);
    expect(reload).not.toHaveBeenCalled();
    expect(event.defaultPrevented).toBe(false);
    expect(sessionStorage.getItem(CHUNK_RELOAD_KEY)).toBeNull();
    unsafe = false;
    fire(window);
    expect(reload).toHaveBeenCalledTimes(1);
    off();
  });

  it('stops listening after the returned cleanup runs', () => {
    install()();
    fire(window);
    expect(reload).not.toHaveBeenCalled();
  });
});

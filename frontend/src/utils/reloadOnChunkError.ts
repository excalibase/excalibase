// A page that stayed open (or cached) across a deploy asks for chunk files the new build
// renamed, so a dynamic import fails ("Failed to fetch dynamically imported module").
// Vite reports that as a `vite:preloadError` window event; reloading fetches the current
// page, whose entry names the current chunks. Reload once, never in a loop.

export const CHUNK_RELOAD_KEY = 'studio:chunk-reload-at';
export const CHUNK_RELOAD_WINDOW_MS = 60_000;

interface Options {
  win?: Window;
  storage?: Pick<Storage, 'getItem' | 'setItem'>;
  reload?: () => void;
  now?: () => number;
  /** True while a reload would cut something off, or nobody asked for the file that failed. */
  mustNotReload?: () => boolean;
}

/** Starts listening; returns the function that stops. */
export function installChunkErrorReload(options: Options = {}): () => void {
  const win = options.win ?? window;
  const storage = options.storage ?? win.sessionStorage;
  const reload = options.reload ?? (() => win.location.reload());
  const now = options.now ?? Date.now;
  // Kept in memory as well, so unreadable session storage cannot turn this into a reload loop.
  let lastReloadAt: number | null = null;

  const recentlyReloaded = (at: number): boolean => {
    let stored: number | null = null;
    try {
      const raw = storage.getItem(CHUNK_RELOAD_KEY);
      stored = raw === null ? null : Number(raw);
    } catch {
      stored = null; // unreadable: fall back to the in-memory mark
    }
    const last = Math.max(stored ?? 0, lastReloadAt ?? 0);
    return last > 0 && at - last < CHUNK_RELOAD_WINDOW_MS;
  };

  const onPreloadError = (event: Event) => {
    if (options.mustNotReload?.()) return; // the error reaches the part's boundary, which says it
    const at = now();
    if (recentlyReloaded(at)) return; // already reloaded: let the error reach the error boundary
    lastReloadAt = at;
    try {
      storage.setItem(CHUNK_RELOAD_KEY, String(at));
    } catch {
      // unwritable: the in-memory mark above still covers this page's lifetime
    }
    event.preventDefault();
    reload();
  };

  win.addEventListener('vite:preloadError', onPreloadError);
  return () => win.removeEventListener('vite:preloadError', onPreloadError);
}

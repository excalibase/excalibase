// A part of a page whose file is fetched when first shown, or earlier in the background while the
// browser is idle. A part whose file has arrived draws at once: React.lazy would still show its
// waiting mark, and hold it for a moment.
import { createElement, lazy, type ComponentType, type FunctionComponent } from 'react';

type Load = () => Promise<void>;

let parts: Load[] = [];
let running: Promise<void> | undefined;
let background = false;
const failed = new Set<() => void>();

/** True while a file is being fetched that nobody asked to see. */
export const inBackgroundLoad = (): boolean => background;

/** React keeps a lazy component's failure for good: once it has been said, the next mount needs a new one. */
export function renewFailedParts(): void {
  failed.forEach((renew) => renew());
  failed.clear();
}

export function forgetPartsForTest(): void {
  parts = [];
  running = undefined;
  background = false;
  failed.clear();
}

export function lazyPart<P extends object>(load: () => Promise<ComponentType<P>>): FunctionComponent<P> {
  let loaded: ComponentType<P> | undefined;
  const fetched = async () => {
    loaded = await load();
    return loaded;
  };
  const fresh = (): ComponentType<P> => lazy(async () => {
    try {
      return { default: loaded ?? (await fetched()) };
    } catch (error) {
      failed.add(() => { Lazy = fresh(); });
      throw error;
    }
  }) as unknown as ComponentType<P>;
  let Lazy = fresh();
  parts.push(async () => {
    if (!loaded) await fetched();
  });
  return function Part(props: P) {
    // Does not change while the part stays on screen: a first mount that waits for its file is
    // thrown away, and what mounts then is the part itself.
    return createElement(loaded ?? Lazy, props);
  };
}

async function loadEach(whenIdle: () => Promise<void>): Promise<void> {
  // By index: a file that arrives may register parts of its own.
  for (let i = 0; i < parts.length; i += 1) {
    await whenIdle();
    background = true;
    try {
      await parts[i]();
    } catch {
      // Offline, or a deploy renamed the files. Nobody asked for this part: opening it says what is wrong.
      return;
    } finally {
      background = false;
    }
  }
}

/** Fetches every part, one file at a time, each when the browser is idle. */
export function loadPartsInBackground(whenIdle: () => Promise<void>): Promise<void> {
  running ??= loadEach(whenIdle).finally(() => {
    running = undefined;
  });
  return running;
}

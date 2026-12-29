// A part of a page whose file is fetched when first shown, or earlier in the background while the
// browser is idle. A part whose file has arrived draws at once: React.lazy would still show its
// waiting mark, and hold it for a moment.
import { createElement, lazy, useState, type ComponentType, type FunctionComponent } from 'react';

type Load = () => Promise<void>;

let parts: Load[] = [];
let running: Promise<void> | undefined;
let background = false;

/** True while a file is being fetched that nobody asked to see. */
export const inBackgroundLoad = (): boolean => background;

export function forgetPartsForTest(): void {
  parts = [];
  running = undefined;
  background = false;
}

export function lazyPart<P extends object>(load: () => Promise<ComponentType<P>>): FunctionComponent<P> {
  let loaded: ComponentType<P> | undefined;
  const fetched = async () => {
    loaded = await load();
    return loaded;
  };
  const Lazy = lazy(async () => ({ default: loaded ?? (await fetched()) }));
  parts.push(async () => {
    if (!loaded) await fetched();
  });
  return function Part(props: P) {
    // Chosen once per mount: changing it later would mount the part again and drop what it holds.
    const [Shown] = useState<ComponentType<P>>(() => loaded ?? (Lazy as unknown as ComponentType<P>));
    return createElement(Shown, props);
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

import { useEffect } from 'react';
import { loadPartsInBackground } from '../utils/lazyPart';

// Safari has no requestIdleCallback.
const whenIdle = () => new Promise<void>((done) => {
  if (typeof window.requestIdleCallback === 'function') window.requestIdleCallback(() => done(), { timeout: 2000 });
  else window.setTimeout(done, 200);
});

/** Once the page has drawn, fetches the parts that have not been opened yet. */
export function useLoadPartsWhenIdle(drawn: boolean): void {
  useEffect(() => {
    if (drawn) void loadPartsInBackground(whenIdle);
  }, [drawn]);
}

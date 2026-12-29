import { useEffect } from 'react';
import { loadPartsInBackground } from '../utils/lazyPart';

// Safari has no requestIdleCallback.
const whenIdle = () => new Promise<void>((done) => {
  if (typeof window.requestIdleCallback === 'function') window.requestIdleCallback(() => done(), { timeout: 2000 });
  else window.setTimeout(done, 200);
});

// Chromium only; elsewhere the browser says nothing and the parts are fetched.
const connectionIsCostly = () => {
  const { connection } = navigator as Navigator & { connection?: { saveData?: boolean; effectiveType?: string } };
  return connection?.saveData === true || connection?.effectiveType?.endsWith('2g') === true;
};

/** Once the page has drawn, fetches the parts that have not been opened yet,
 * unless the person asks to save data or is on 2g. */
export function useLoadPartsWhenIdle(drawn: boolean): void {
  useEffect(() => {
    if (drawn && !connectionIsCostly()) void loadPartsInBackground(whenIdle);
  }, [drawn]);
}

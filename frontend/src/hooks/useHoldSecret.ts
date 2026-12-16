import { useEffect } from 'react';
import { LEAVE_WARNING, useHeldSecret } from '../stores/held-secret';

// While a value that is shown once is on screen: in-app links and the palette ask first (mayLeave), and closing or
// reloading the tab is warned about by the browser.
export function useHoldSecret(id: string, held: boolean): void {
  useEffect(() => {
    if (!held) return undefined;
    const { hold, release } = useHeldSecret.getState();
    hold(id);
    const warn = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = LEAVE_WARNING;
    };
    window.addEventListener('beforeunload', warn);
    return () => {
      release(id);
      window.removeEventListener('beforeunload', warn);
    };
  }, [id, held]);
}

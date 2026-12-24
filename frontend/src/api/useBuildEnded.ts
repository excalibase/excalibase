import { useEffect, useRef } from 'react';

// Calls onEnd once when a build that was seen queued or running no longer is. active is the ids of the
// builds under way, joined by commas; onEnd must keep its identity between renders.
export function useBuildEnded(active: string, onEnd: () => void) {
  const wasActive = useRef('');
  useEffect(() => {
    const still = new Set(active.split(','));
    const ended = wasActive.current.split(',').some((id) => id !== '' && !still.has(id));
    wasActive.current = active;
    if (ended) onEnd();
  }, [active, onEnd]);
}

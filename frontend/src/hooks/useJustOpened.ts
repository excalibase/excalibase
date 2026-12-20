import { useEffect, useState } from 'react';

// How long a port that was just opened may stay silent. The slowest first connection measured took 17 s (bug 53).
export const JUST_OPENED_MS = 30_000;

// useJustOpened is true for the first half minute after `opened` turns true. The control plane sees the port
// exist at once, but nothing in Kubernetes reports when the servers started to answer on it.
export function useJustOpened(opened: boolean): boolean {
  const [recent, setRecent] = useState(false);
  useEffect(() => {
    setRecent(opened);
    if (!opened) return undefined;
    const timer = setTimeout(() => setRecent(false), JUST_OPENED_MS);
    return () => clearTimeout(timer);
  }, [opened]);
  return recent;
}

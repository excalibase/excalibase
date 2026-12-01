// Which notices this browser has dismissed, by id. Storage can be blocked or full, so every
// access is guarded: without it a dismissal lasts until the page closes.

const KEY = 'studio.noticeDismissed';
// Notices are rare; a short list keeps the entry small.
const KEEP = 20;

function read(): string[] {
  try {
    const parsed: unknown = JSON.parse(localStorage.getItem(KEY) ?? '[]');
    return Array.isArray(parsed) ? parsed.filter((id): id is string => typeof id === 'string') : [];
  } catch {
    return [];
  }
}

export function wasNoticeDismissed(id: string): boolean {
  return read().includes(id);
}

export function rememberNoticeDismissed(id: string): void {
  try {
    localStorage.setItem(KEY, JSON.stringify([...read().filter((seen) => seen !== id), id].slice(-KEEP)));
  } catch {
    // The dismissal lasts until the page closes.
  }
}

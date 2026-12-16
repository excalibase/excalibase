import { create } from 'zustand';

interface HeldSecret {
  // One entry per panel that is showing a value it will not show again.
  holders: string[];
  hold: (id: string) => void;
  release: (id: string) => void;
}

export const useHeldSecret = create<HeldSecret>((set) => ({
  holders: [],
  hold: (id) => set((s) => (s.holders.includes(id) ? s : { holders: [...s.holders, id] })),
  release: (id) => set((s) => ({ holders: s.holders.filter((h) => h !== id) })),
}));

export const LEAVE_WARNING = 'A secret is on screen and is shown once. If you leave now it is gone and you will have to make a new one. Leave anyway?';

// True when the person may go on: nothing is held, or they confirmed.
export const mayLeave = (): boolean => useHeldSecret.getState().holders.length === 0 || window.confirm(LEAVE_WARNING);

const historyIdx = (): number | undefined => {
  const idx = (window.history.state as { idx?: unknown } | null)?.idx;
  return typeof idx === 'number' ? idx : undefined;
};

// Back and forward unmount the page without any link being clicked. While anything is held the move is asked
// about first, before the router sees it (this listener is added at load, ahead of the router's), and a refusal
// puts the history back where it was.
let at = historyIdx();
let undoing = false;
window.addEventListener('popstate', (event) => {
  if (undoing) {
    undoing = false;
    event.stopImmediatePropagation();
    return;
  }
  const to = historyIdx();
  if (useHeldSecret.getState().holders.length === 0 || window.confirm(LEAVE_WARNING)) {
    at = to;
    return;
  }
  event.stopImmediatePropagation();
  undoing = true;
  window.history.go(at !== undefined && to !== undefined ? at - to : 1);
});
useHeldSecret.subscribe((state, before) => {
  if (before.holders.length === 0 && state.holders.length > 0) {
    at = historyIdx();
    undoing = false;
  }
});

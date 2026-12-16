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

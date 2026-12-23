import { create } from 'zustand';

export interface IssuedKeys {
  shares: string[];
  threshold: number;
}

// The vault's unseal keys, from the moment the server issues them until the admin says they are saved. The
// server shows them once, so no route, guard or refetch may take them off the screen while they are here.
// In memory only: never in browser storage or the address.
interface UnsavedVaultKeys {
  keys: IssuedKeys | null;
  keep: (keys: IssuedKeys) => void;
  confirm: () => void;
}

export const useUnsavedVaultKeys = create<UnsavedVaultKeys>((set) => ({
  keys: null,
  keep: (keys) => set({ keys }),
  confirm: () => set({ keys: null }),
}));

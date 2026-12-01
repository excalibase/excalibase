import { useQuery } from '@tanstack/react-query';
import { getNetworkAttacks, type AttackWindow } from '../api/adminNetwork';

// Asked for only while the Network tab is open, so a server with the flag off is never called.
export const useNetworkAttacks = (window: AttackWindow) =>
  useQuery({ queryKey: ['admin', 'network', 'attacks', window], queryFn: () => getNetworkAttacks(window), staleTime: 30_000, retry: false });

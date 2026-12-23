import { createContext, useContext, useEffect, useId } from 'react';

// Text typed on the Visual tab that the policy does not hold yet. While there is some, saving or leaving the tab
// would drop it without a word, and a rule could come out wider than the person meant.
export const PendingInput = createContext<(id: string, pending: boolean) => void>(() => {});

export function usePendingInput(pending: boolean) {
  const report = useContext(PendingInput);
  const id = useId();
  useEffect(() => {
    report(id, pending);
    return () => report(id, false);
  }, [report, id, pending]);
}

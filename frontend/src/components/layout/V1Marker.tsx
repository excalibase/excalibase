import type { ReactNode } from 'react';

// Wraps a page that only the flag-off Studio shows. It draws nothing (display: contents); the route test looks for it,
// so a v1 page that becomes reachable with studio_v2 on fails there.
export function V1Marker({ name, children }: { readonly name: string; readonly children: ReactNode }) {
  return <div data-v1={name} className="contents">{children}</div>;
}

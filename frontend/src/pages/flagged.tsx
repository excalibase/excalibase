import { Suspense } from 'react';
import type { ComponentType } from 'react';
import { useStudioV2 } from '../hooks/useDeploymentMode';

// A page with a Studio v2 version: the studio_v2 flag picks which one a route shows. The v2 page is lazy.
export function flagged(V1: ComponentType, V2: ComponentType) {
  return function FlaggedRoute() {
    const { enabled } = useStudioV2();
    return enabled ? <Suspense fallback={null}><V2 /></Suspense> : <V1 />;
  };
}

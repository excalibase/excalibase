import type { ReactNode } from 'react';
import { useStudioV2 } from '../../../hooks/useDeploymentMode';

// A page's title: the h1 with studio_v2, the h3 it always was without.
export function PageTitle({ children, className = '' }: { readonly children: ReactNode; readonly className?: string }) {
  const { enabled } = useStudioV2();
  const Heading = enabled ? 'h1' : 'h3';
  const size = enabled ? 'text-xl' : 'text-lg';
  return <Heading className={`flex items-center gap-2 ${size} font-semibold text-text-primary ${className}`.trim()}>{children}</Heading>;
}

import type { ReactNode } from 'react';
import { useStudioV2 } from '../../../hooks/useDeploymentMode';
import { PAGE_TITLE_CLASS } from './pageStyles';

// A page's title: the h1 with studio_v2, the h3 it always was without.
export function PageTitle({ children }: { readonly children: ReactNode }) {
  const { enabled } = useStudioV2();
  const Heading = enabled ? 'h1' : 'h3';
  return <Heading className={`flex items-center gap-2 ${enabled ? PAGE_TITLE_CLASS : 'text-lg font-semibold text-text-primary'}`}>{children}</Heading>;
}

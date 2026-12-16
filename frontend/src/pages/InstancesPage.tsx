import { lazy, Suspense } from 'react';
import { LayoutLoading } from '../components/layout/v2/LayoutLoading';

const ProjectsPage = lazy(() => import('./home/ProjectsPage').then((m) => ({ default: m.ProjectsPage })));

// The shared projects table.
export function InstancesPage() {
  return <Suspense fallback={<LayoutLoading />}><ProjectsPage /></Suspense>;
}

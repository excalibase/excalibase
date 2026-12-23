import { lazy, Suspense } from 'react';
import { FeatureGate } from '../components/FeatureGate';
import { LoadingRows } from '../components/project/v2/ProjectPage';

// The workflow pages (EXC-296), each explaining itself where the feature is off.
const List = lazy(() => import('../components/project/v2/workflows/WorkflowsPage').then((m) => ({ default: m.WorkflowsPage })));
const Edit = lazy(() => import('../components/project/v2/workflows/WorkflowEditorPage').then((m) => ({ default: m.WorkflowEditorPage })));
const Run = lazy(() => import('../components/project/v2/workflows/RunPage').then((m) => ({ default: m.RunPage })));

const gated = (page: React.ReactNode) => (
  <FeatureGate feature="workflows">
    <Suspense fallback={<LoadingRows label="Loading the page" />}>{page}</Suspense>
  </FeatureGate>
);

export const WorkflowsRoute = () => gated(<List />);
export const WorkflowEditorRoute = () => gated(<Edit />);
export const WorkflowRunRoute = () => gated(<Run />);

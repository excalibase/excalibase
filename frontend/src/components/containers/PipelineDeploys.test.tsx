import { describe, test, expect, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { PipelineDeploys } from './PipelineDeploys';
import { RERUN_NOTE, rerunText } from './pipelineCopy';
import { ROLLBACK_WINDOW } from './appCopy';
import type { Deploy } from '../../api/apps';

const builtImage = 'registry.excalibase.internal/proj-1/web@sha256:' + 'a'.repeat(64);

const deploy = (
  revision: number,
  status: Deploy['status'],
  overrides: Partial<Deploy> = {},
): Deploy => ({
  id: `dep-${revision}`,
  appId: 'app-1',
  projectId: 'proj-1',
  revision,
  image: builtImage,
  source: 'git-build',
  status,
  createdBy: 'dev@example.com',
  createdAt: '2026-10-01T10:00:00Z',
  ...overrides,
});

describe('PipelineDeploys', () => {
  test('rolls back only to the git-built deploys whose images the registry keeps, and the running one', () => {
    const total = ROLLBACK_WINDOW + 3;
    const deploys = Array.from({ length: total }, (_, index) => deploy(total - index, 'failed'));
    deploys[total - 1] = deploy(1, 'succeeded');
    render(<PipelineDeploys deploys={deploys} busy={false} onRedeploy={vi.fn()} />);
    expect(screen.getByTestId(`redeploy-dep-${total}`)).toBeInTheDocument();
    expect(screen.getByTestId('rollback-dep-4')).toBeInTheDocument();
    expect(screen.queryByTestId('rollback-dep-3')).not.toBeInTheDocument();
    expect(screen.queryByTestId('rollback-dep-2')).not.toBeInTheDocument();
    expect(screen.getByTestId('rollback-dep-1')).toBeInTheDocument();
  });

  test('an image deploy at index 12 still rolls back; a git-built one there does not', () => {
    const total = ROLLBACK_WINDOW + 3;
    const newer = Array.from({ length: total - 1 }, (_, index) =>
      deploy(total - index, 'succeeded', { source: 'studio', image: 'nginx:1.27' }),
    );
    const image = deploy(1, 'superseded', {
      source: 'api',
      image: 'ghcr.io/acme/web@sha256:' + 'b'.repeat(64),
    });
    const { unmount } = render(
      <PipelineDeploys deploys={[...newer, image]} busy={false} onRedeploy={vi.fn()} />,
    );
    expect(screen.getByTestId('rollback-dep-1')).toBeInTheDocument();
    unmount();
    render(
      <PipelineDeploys
        deploys={[...newer, deploy(1, 'superseded')]}
        busy={false}
        onRedeploy={vi.fn()}
      />,
    );
    expect(screen.queryByTestId('rollback-dep-1')).not.toBeInTheDocument();
  });

  test('the roll back confirmation says which variables it runs with', () => {
    render(<PipelineDeploys deploys={[deploy(2, 'succeeded'), deploy(1, 'succeeded')]} busy={false} onRedeploy={vi.fn()} />);
    fireEvent.click(screen.getByTestId('rollback-dep-1'));
    expect(screen.getByTestId('rollback-confirm-text')).toHaveTextContent(rerunText(1));
    expect(screen.getByTestId('rollback-confirm-text')).toHaveTextContent('Database migrations are not touched');
  });

  test('the list says what Redeploy runs, since that button asks nothing', () => {
    render(<PipelineDeploys deploys={[deploy(1, 'succeeded')]} busy={false} onRedeploy={vi.fn()} />);
    expect(screen.getByText(RERUN_NOTE)).toBeInTheDocument();
  });

  test('a redeploy is marked with the revision it ran again', () => {
    render(<PipelineDeploys deploys={[deploy(3, 'succeeded', { redeployOf: 'dep-1' }), deploy(2, 'succeeded', { redeployOf: 'gone' }), deploy(1, 'succeeded')]} busy={false} onRedeploy={vi.fn()} />);
    expect(screen.getByTestId('pipeline-deploy-dep-3')).toHaveTextContent('Redeploy of revision 1');
    expect(screen.getByTestId('pipeline-deploy-dep-2')).toHaveTextContent('Redeploy of an earlier revision');
    expect(screen.getByTestId('pipeline-deploy-dep-1')).not.toHaveTextContent('Redeploy of');
  });
});

import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { EnvCodeNotice } from './EnvCodeNotice';
import type { App } from '../../api/apps';
import { useSupportEmail } from '../../hooks/useDeploymentMode';

vi.mock('../../hooks/useDeploymentMode', () => ({ useSupportEmail: vi.fn() }));

const stopped: App = {
  id: 'app-1',
  projectId: 'proj-1',
  name: 'web',
  image: 'nginx:1.27',
  env: [],
  port: 8080,
  replicas: 1,
  tier: 'STANDARD',
  status: 'PAUSED',
  suspension: {
    kind: 'env-code',
    reason: 'its settings load code from outside its image (NODE_OPTIONS)',
    restarts: 0,
    windowMinutes: 0,
    at: '2026-12-02T10:00:00Z',
  },
  version: 3,
  createdAt: '2026-09-20T10:00:00Z',
  updatedAt: '2026-09-20T10:00:00Z',
};

describe('EnvCodeNotice', () => {
  test('says why the app was stopped, how to fix it and where to write', () => {
    vi.mocked(useSupportEmail).mockReturnValue('help@selfhost.example');
    render(<EnvCodeNotice app={stopped} />);
    expect(screen.getByTestId('env-code-text')).toHaveTextContent(
      'Stopped: its settings load code from outside its image (NODE_OPTIONS)',
    );
    expect(screen.getByTestId('env-code-help')).toHaveTextContent('support ticket');
    expect(screen.getByRole('link', { name: 'help@selfhost.example' })).toHaveAttribute(
      'href',
      'mailto:help@selfhost.example',
    );
  });

  test('names no address the server did not give', () => {
    vi.mocked(useSupportEmail).mockReturnValue(undefined);
    render(<EnvCodeNotice app={stopped} />);
    expect(screen.getByTestId('env-code-help')).toHaveTextContent('support ticket');
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
    expect(screen.getByTestId('env-code-help')).not.toHaveTextContent('excalibase.io');
  });

  test('shows nothing for a crash-loop stop, which has its own notice', () => {
    render(<EnvCodeNotice app={{ ...stopped, suspension: { ...stopped.suspension!, kind: 'crash-loop' } }} />);
    expect(screen.queryByTestId('env-code-notice')).not.toBeInTheDocument();
  });

  test('shows nothing once the app runs again, whatever a stale record says', () => {
    render(<EnvCodeNotice app={{ ...stopped, status: 'ACTIVE' }} />);
    expect(screen.queryByTestId('env-code-notice')).not.toBeInTheDocument();
  });
});

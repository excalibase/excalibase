import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SuspendResultNotice } from './SuspendResultNotice';
import type { SuspendResult } from '../../api/adminConsole';

const base: SuspendResult = { userId: 'u1', status: 'active', appsStopped: [], appsRestored: [], appsFailed: [] };

describe('SuspendResultNotice', () => {
  test('an unsuspend whose serving could not be restored says which project and that it is tried again', () => {
    render(<SuspendResultNotice result={{ ...base, servingFailed: [{ projectId: 'proj-1', step: 'public database port', reason: 'project is busy' }] }} onDismiss={vi.fn()} />);
    const notice = screen.getByRole('status');
    expect(notice).toHaveTextContent('Serving could not be restored for: proj-1 (public database port: project is busy); tried again by itself.');
    expect(notice).toHaveClass('text-warn-text');
  });

  test('a suspend that could not stop serving says so and that it is tried again', () => {
    render(<SuspendResultNotice result={{ ...base, status: 'suspended', servingFailed: [{ projectId: 'proj-2', step: 'sites', reason: 'down' }] }} onDismiss={vi.fn()} />);
    expect(screen.getByRole('status')).toHaveTextContent('Serving could not be stopped for: proj-2 (sites: down); tried again by itself.');
  });

  test('the retry shows only when serving or an app failed, and calls back', async () => {
    const onRetry = vi.fn();
    const failure = { projectId: 'p', step: 'sites', reason: 'down' };
    const { rerender } = render(<SuspendResultNotice result={{ ...base, servingFailed: [failure] }} onDismiss={vi.fn()} onRetry={onRetry} />);
    await userEvent.click(screen.getByRole('button', { name: 'Retry unsuspend' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
    rerender(<SuspendResultNotice result={{ ...base, appsFailed: [{ projectId: 'p', appId: 'a', appName: 'web', reason: 'the app did not start' }] }} onDismiss={vi.fn()} onRetry={onRetry} />);
    await userEvent.click(screen.getByRole('button', { name: 'Retry unsuspend' }));
    expect(onRetry).toHaveBeenCalledTimes(2);
    rerender(<SuspendResultNotice result={base} onDismiss={vi.fn()} onRetry={onRetry} />);
    expect(screen.queryByRole('button', { name: /Retry/ })).toBeNull();
  });

  test('a clean result mentions no serving failure and is green', async () => {
    const onDismiss = vi.fn();
    render(<SuspendResultNotice result={base} onDismiss={onDismiss} />);
    expect(screen.getByRole('status')).not.toHaveTextContent('Serving could not');
    expect(screen.getByRole('status')).toHaveClass('text-ok-text');
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(onDismiss).toHaveBeenCalled();
  });
});

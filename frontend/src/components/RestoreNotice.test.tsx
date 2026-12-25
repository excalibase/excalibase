import { describe, expect, test } from 'vitest';
import { render, screen } from '@testing-library/react';
import { RestoreNotice } from './RestoreNotice';
import type { DatabaseInstance } from '../types';

const project = (more: Partial<DatabaseInstance>) =>
  ({ projectId: 'p-1', status: 'ACTIVE', ...more }) as DatabaseInstance;

const STOPPED = 'this restore has not succeeded; the data from just before it is in backup b-1';

describe('RestoreNotice', () => {
  test('a project a restore stopped shows the server sentence', () => {
    render(<RestoreNotice project={project({ status: 'RESTORING', currentStep: 'RESTORE_INTERRUPTED', failureMessage: STOPPED })} />);
    expect(screen.getByTestId('restore-notice')).toHaveTextContent(STOPPED);
  });

  test('the backups a restore saved stay listed once the project runs again', () => {
    render(<RestoreNotice project={project({ savedCopies: [{ backupId: 'b-2', writtenUntil: '2026-12-25T01:00:00Z' }] })} />);
    const notice = screen.getByTestId('restore-notice');
    expect(notice).toHaveTextContent('b-2');
    expect(notice).toHaveTextContent('2026-12-25T01:00:00Z');
  });

  test('a saved backup says how long it is kept and claims no replace', () => {
    render(<RestoreNotice project={project({ backupRetentionDays: 7, savedCopies: [{ backupId: 'b-2', writtenUntil: '2026-12-25T01:00:00Z' }] })} />);
    const notice = screen.getByTestId('restore-notice');
    expect(notice).toHaveTextContent('Saved before a restore of this project: backup b-2');
    expect(notice).toHaveTextContent('kept as long as your other backups, 7 days');
    expect(notice).not.toHaveTextContent('replaced');
  });

  test('a running project with nothing saved shows nothing', () => {
    const { container } = render(<RestoreNotice project={project({ failureMessage: STOPPED })} />);
    expect(container).toBeEmptyDOMElement();
  });
});

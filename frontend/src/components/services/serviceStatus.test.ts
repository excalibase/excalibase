import { describe, test, expect } from 'vitest';
import { databaseServiceStatus, serviceStatusLabel } from './serviceStatus';
import type { DatabaseInstance } from '../../types';

const project = (status: string, currentStage = 'COMPLETED') =>
  ({ status, currentStage }) as unknown as Pick<DatabaseInstance, 'status' | 'currentStage'>;

describe('databaseServiceStatus', () => {
  test.each([
    ['ACTIVE', 'COMPLETED', 'Running', 'success'],
    ['PROVISIONING', 'CRD_DEPLOYMENT', 'Provisioning', 'progress'],
    ['FAILED', 'FAILED', 'Failed', 'error'],
    ['PAUSED', 'COMPLETED', 'Paused', 'warning'],
    ['PAUSING', 'COMPLETED', 'Pausing', 'progress'],
    ['RESUMING', 'COMPLETED', 'Resuming', 'progress'],
    ['RESTORING', 'COMPLETED', 'Restoring', 'progress'],
    ['UPGRADING', 'COMPLETED', 'Upgrading', 'progress'],
    ['PENDING_DELETION', 'COMPLETED', 'Scheduled for deletion', 'warning'],
    ['DELETING', 'COMPLETED', 'Deleting', 'progress'],
  ])('%s reads as %s', (status, stage, label, tone) => {
    expect(databaseServiceStatus(project(status, stage))).toEqual({ label, tone });
  });

  test('a failed pipeline reads as failed whatever the status says', () => {
    expect(databaseServiceStatus(project('PROVISIONING', 'FAILED'))).toEqual({
      label: 'Failed',
      tone: 'error',
    });
  });

  test('an unknown status is shown as it is, not guessed', () => {
    expect(databaseServiceStatus(project('SOMETHING_NEW'))).toEqual({
      label: 'SOMETHING_NEW',
      tone: 'neutral',
    });
  });
});

describe('serviceStatusLabel', () => {
  test.each([
    ['PENDING_DELETION', 'Scheduled for deletion'],
    ['DELETING', 'Deleting'],
    ['BACKUPS_PENDING_DELETE', 'Deleted, backups pending purge'],
    ['ACTIVE', 'Active'],
    ['PAUSED', 'Paused'],
    ['SOME_NEW_STATE', 'Some new state'],
    ['', ''],
  ])('%s reads as %s', (status, label) => {
    expect(serviceStatusLabel(status)).toBe(label);
  });
});

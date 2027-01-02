import { formatInstant } from './instant';

// A database that goes without its project, because another database of the project stays or still waits for its own
// deletion and can be taken back. othersStay: at least one of them is not leaving at all.
export interface LeavesAlone {
  readonly name: string;
  readonly othersStay: boolean;
}

// What a page calls the thing whose deletion it speaks of (EXC-1653, EXC-1644).
export const deletionSubject = (alone: LeavesAlone | undefined, project: 'This project' | 'The project'): string =>
  alone ? `The database ${alone.name}` : project;

export const scheduledForDeletion = (dueAt: string | undefined, alone?: LeavesAlone): string =>
  `${deletionSubject(alone, 'This project')} is scheduled for deletion on ${dueAt ? formatInstant(dueAt) : 'its due date'}.`;

// What is stopped and kept until then, and the way back.
export function untilDeletion(noDatabase: boolean, alone?: LeavesAlone): string {
  if (noDatabase) return 'Its containers are stopped and its files kept until then. An org owner can cancel. Then start the apps that were running with one button.';
  if (alone?.othersStay) return 'It is stopped and its data kept until then. The project and its other databases stay. An org owner can cancel; then resume the database.';
  return 'Its database and containers are stopped and its data kept until then. An org owner can cancel; resume the project, then start the apps that were running with one button.';
}

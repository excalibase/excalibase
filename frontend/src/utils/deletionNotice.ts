import { formatInstant } from './instant';

// What is scheduled for deletion: one database of several, when its project stays, else the project (EXC-1653).
export const scheduledForDeletion = (dueAt: string | undefined, database?: string): string =>
  `${database ? `The database ${database}` : 'This project'} is scheduled for deletion on ${dueAt ? formatInstant(dueAt) : 'its due date'}.`;

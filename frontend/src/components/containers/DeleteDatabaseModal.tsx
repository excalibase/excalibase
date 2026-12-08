import { ConfirmModal } from '../ui/ConfirmModal';
import { useDatabaseSiblings, type DatabaseSiblings } from '../../api/projectDatabases';
import type { DatabaseInstance } from '../../types';

interface DeleteDatabaseModalProps {
  readonly open: boolean;
  readonly project: DatabaseInstance;
  // What the modal says when the project holds one database: unchanged by this feature.
  readonly legacyMessage: string;
  readonly onClose: () => void;
  readonly onConfirm: () => void | Promise<unknown>;
  readonly loading: boolean;
}

const names = (databases: readonly { name: string }[]): string =>
  databases.map((database) => database.name).join(', ');

// One database of several goes: which one, and what stays beside it (EXC-946).
function severalMessage(siblings: DatabaseSiblings, projectId: string): string {
  const { self, others, container, readers } = siblings;
  const reading =
    readers.length > 0 ? ` These apps read it: ${readers.join(', ')}; they lose it.` : '';
  return (
    `This stops the database ${self.name} (${self.databaseName || projectId}, id ${projectId}) now and permanently deletes its data after 7 days. ` +
    `An org owner can cancel until then. The project ${container.name} stays, and so do the other databases (${names(others)}) and the project's ` +
    `apps, files and members.${reading}`
  );
}

// The last database of a project that holds more than the database: what goes with it.
const lastMessage = (legacy: string): string =>
  `${legacy} This is the project's last database: the project's apps, files and members go with it.`;

// Delete confirmation for a database. With one database, or the flag off, it is the confirmation it always was; with
// two or more it names the database that goes and what stays, and asks for that database's name, not the project's.
export function DeleteDatabaseModal({
  open,
  project,
  legacyMessage,
  onClose,
  onConfirm,
  loading,
}: DeleteDatabaseModalProps) {
  const siblings = useDatabaseSiblings(project.projectId);
  const several = siblings !== undefined && siblings.others.length > 0;
  if (siblings && several) {
    return (
      <ConfirmModal
        open={open}
        onClose={onClose}
        onConfirm={onConfirm}
        title={`Delete database ${siblings.self.name}`}
        message={severalMessage(siblings, project.projectId)}
        confirmText={siblings.self.name}
        confirmLabel="Delete database"
        destructive
        loading={loading}
      />
    );
  }
  const last = siblings !== undefined && siblings.otherServices > 0;
  return (
    <ConfirmModal
      open={open}
      onClose={onClose}
      onConfirm={onConfirm}
      title="Delete Project"
      message={last ? lastMessage(legacyMessage) : legacyMessage}
      confirmText={project.projectId}
      confirmLabel="Delete Project"
      destructive
      loading={loading}
    />
  );
}

import { useEffect, useRef, useState, type SyntheticEvent } from 'react';
import { ConfirmModal } from '../ui/ConfirmModal';
import { Button } from '../Button';
import { useDatabaseSiblings, type DatabaseSiblings } from '../../api/projectDatabases';
import { isRestoreInterrupted, STOPPED_RESTORE_DELETE } from '../../utils/restoreState';
import { isMySQLProject, MYSQL_USERS_NOT_KEPT } from '../../utils/engine';
import type { DatabaseInstance } from '../../types';

interface DeleteDatabaseModalProps {
  readonly open: boolean;
  readonly project: DatabaseInstance;
  // What the modal says when the project holds one database: unchanged by this feature.
  readonly legacyMessage: string;
  readonly onClose: () => void;
  // lastDatabase is what this modal told the user; undefined when it said nothing of the project's other databases.
  // confirmDeleteBackups is the checkbox: false unless the user ticked it.
  // deleteNow is present, and true, only when the person chose to skip the 7-day wait (EXC-1111b).
  // withoutLastBackup is present, and true, only when a last backup failed and the person chose to go without one.
  readonly onConfirm: (told: { readonly lastDatabase?: boolean; readonly confirmDeleteBackups: boolean; readonly deleteNow?: true; readonly withoutLastBackup?: true }) => void | Promise<unknown>;
  readonly loading: boolean;
}

const names = (databases: readonly { name: string }[]): string =>
  databases.map((database) => database.name).join(', ');

// A database that waits for its own deletion stays for now, and can still be taken back (EXC-1644).
const waitingToo = (waiting: readonly { name: string }[]): string =>
  `${names(waiting)}, which ${waiting.length === 1 ? 'waits for its' : 'wait for their'} own deletion and can still be taken back`;

type Timing = 'wait' | 'stopped restore' | 'now';

// One database of several goes: which one, what goes with it, and what stays (EXC-946). Traced against the
// deletion steps: the database's files, functions, access rules and end users go with it; its backups are kept
// for 13 days, or all go with it when the wait is ended; the project, its other databases, its apps and its members stay.
function severalMessage(siblings: DatabaseSiblings, projectId: string, timing: Timing): string {
  const { self, others, waiting, container, readers } = siblings;
  const databases = waiting.length > 0 ? `${names(others)}; ${waitingToo(waiting)}` : names(others);
  const reading =
    readers.length > 0 ? ` These apps read it and lose it: ${readers.join(', ')}.` : '';
  const unread = siblings.unread.length > 0 ? ` Apps added from the page of ${siblings.unread.join(', ')} could not be listed: they may read it too.` : '';
  const which = `the database ${self.name} (${self.databaseName || projectId}, id ${projectId}) now`;
  const lead: Record<Timing, string> = {
    wait: `This stops ${which} and permanently deletes it after 7 days; an org owner can cancel until then.`,
    'stopped restore': `This permanently deletes ${which}. ${STOPPED_RESTORE_DELETE}`,
    now: `This permanently deletes ${which}, without waiting for the rest of the 7 days.`,
  };
  return (
    `${lead[timing]} ` +
    `What goes with it: its data, end users, files, functions, access rules, S3 keys, secrets, sign-in settings and public address. ${timing === 'now' ? 'All its backups are deleted too.' : 'Its backups are kept for 13 days.'} ` +
    `What stays: the project ${container.name}, its other databases (${databases}), its apps and its members.${reading}${unread} ` +
    (timing === 'now' ? "This can't be undone." : 'A database that still has apps or sites filed under it cannot be deleted while others stay: remove them first.')
  );
}

// No other database stays, but one waits for its own deletion and can still be taken back: until it goes too, only this
// database goes (EXC-1644). The server always deletes the database that holds the project's place for apps last,
// whether there are apps or not, and refuses it before that.
function waitingMessage({ self, waiting, container }: DatabaseSiblings, projectId: string): string {
  return (
    `This permanently deletes the database ${self.name} (${self.databaseName || projectId}, id ${projectId}) now. ` +
    'What goes with it: its data, end users, files, functions, access rules, S3 keys, secrets, sign-in settings and public address. All its backups are deleted too. ' +
    `What stays: ${waitingToo(waiting)}. The project ${container.name}, its apps and its members go only with its last database. ` +
    `One database of a project is always deleted last: the one its apps and sites run beside, also when there are none. If that is ${self.name}, this is refused, and nothing is deleted, until the deletion of ${names(waiting)} has begun. This can't be undone.`
  );
}

const KEPT_DAYS = 13;

// What the checkbox does, in both of its states. A project goes with its apps: their disks are copied first and the
// copy is kept like a backup, unless the backups are deleted too, and then no copy is made. One database of several
// goes alone: the apps and their disks stay either way.
function backupsEffect(deleteBackups: boolean, leavesApps: boolean): string {
  if (leavesApps) {
    return deleteBackups
      ? 'Its backups are deleted with it. The project\'s apps and their disks stay.'
      : `Its backups are kept for ${KEPT_DAYS} days after the deletion, then deleted. The project's apps and their disks stay.`;
  }
  return deleteBackups
    ? 'The backups are deleted with the project, and the disks of its apps are deleted with the apps. No copy of any app\'s disk is made.'
    : `A backup is kept for ${KEPT_DAYS} days after the deletion, then deleted: the project's backups, and a copy of the disk of each app that has one.`;
}

interface BackupsChoiceProps {
  readonly checked: boolean;
  readonly onChange: (checked: boolean) => void;
  readonly leavesApps: boolean;
  readonly mysql: boolean;
  // Delete now always deletes the backups: the box stays ticked and cannot be changed.
  readonly locked?: boolean;
}

function BackupsChoice({ checked, onChange, leavesApps, mysql, locked = false }: Readonly<BackupsChoiceProps>) {
  return (
    <div className="space-y-2">
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input type="checkbox" className="mt-1" checked={checked} disabled={locked} onChange={(event) => onChange(event.target.checked)} />
        <span>Also delete the backups. This can&apos;t be undone.</span>
      </label>
      <p className="text-xs text-text-secondary" data-testid="delete-backups-effect">
        {backupsEffect(checked, leavesApps)}
      </p>
      {mysql && !checked && <p className="text-sm text-warn-text">{MYSQL_USERS_NOT_KEPT}</p>}
    </div>
  );
}

// The server's words for a deletion it gave up because no last backup could be made.
const LAST_BACKUP_FAILED = 'a last backup could not be made';

interface LastBackupChoiceProps {
  readonly checked: boolean;
  readonly onChange: (checked: boolean) => void;
  readonly failure: string;
}

// What the server said of the failed backup, and the choice to delete without one.
function LastBackupChoice({ checked, onChange, failure }: Readonly<LastBackupChoiceProps>) {
  return (
    <div className="space-y-2">
      <p className="text-xs text-text-secondary">{failure}</p>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input type="checkbox" className="mt-1" data-testid="delete-without-last-backup" checked={checked} onChange={(event) => onChange(event.target.checked)} />
        <span>Delete without a last backup. The backups there are stay.</span>
      </label>
    </div>
  );
}

interface TimingChoiceProps {
  readonly now: boolean;
  readonly onChange: (now: boolean) => void;
}

// When a project goes: after the 7 days it waits (the default, cancellable), or now, after the id is typed.
function TimingChoice({ now, onChange }: Readonly<TimingChoiceProps>) {
  return (
    <fieldset className="space-y-2">
      <legend className="sr-only">When to delete</legend>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input type="radio" name="delete-timing" className="mt-1" data-testid="delete-timing-wait" checked={!now} onChange={() => onChange(false)} />
        <span>Wait 7 days. An org owner can cancel until then.</span>
      </label>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input type="radio" name="delete-timing" className="mt-1" data-testid="delete-timing-now" checked={now} onChange={() => onChange(true)} />
        <span>Delete now, permanently. No wait, and no way back.</span>
      </label>
    </fieldset>
  );
}

const nowMessage = (projectId: string): string =>
  `This permanently deletes "${projectId}" now, with no 7-day wait: its data, files, apps and members go, and all its backups are deleted too. This can't be undone.`;

// The last database of a project, or a project that has none: the project goes with it.
const lastMessage = (legacy: string, noDatabase: boolean): string =>
  noDatabase
    ? `${legacy} The project's apps, files and members go with it.`
    : `${legacy} This is the project's last database: the project's apps, files and members go with it.`;

// The same for a deletion that waits its 7 days.
const stillWaiting = ({ self, waiting, container }: DatabaseSiblings): string =>
  `This is the database ${self.name} of the project ${container.name}. ${names(waiting)} ${waiting.length === 1 ? 'waits' : 'wait'} for deletion too and can still be taken back. The project, its apps and its members go only with its last database.`;

interface Wording {
  readonly title: string;
  readonly message: string;
  readonly button: string;
}

// What the window says when no other database of the project stays: the project goes, or, with one that still waits
// for its own deletion, only this database.
function lastWording({ projectId, noDatabase }: DatabaseInstance, siblings: DatabaseSiblings | undefined, now: boolean, waited: string): Wording {
  if (siblings && siblings.waiting.length > 0) {
    const title = `Delete database ${siblings.self.name}`;
    if (now) return { title, message: waitingMessage(siblings, projectId), button: 'Delete now' };
    return { title, message: `${waited} ${stillWaiting(siblings)}`, button: 'Delete database' };
  }
  const title = 'Delete Project';
  if (now) return { title, message: nowMessage(projectId), button: 'Delete now' };
  const holdsMore = siblings !== undefined && siblings.otherServices > 0;
  return { title, message: holdsMore ? lastMessage(waited, noDatabase === true) : waited, button: title };
}

// The same for a database whose 7 days are already running.
function scheduledWording(projectId: string, siblings: DatabaseSiblings | undefined): Wording {
  const button = 'Delete now';
  if (siblings && siblings.others.length + siblings.waiting.length > 0) {
    const message = siblings.others.length > 0 ? severalMessage(siblings, projectId, 'now') : waitingMessage(siblings, projectId);
    return { title: `Delete database ${siblings.self.name} now`, message, button };
  }
  return {
    title: button,
    message: `This permanently deletes "${projectId}" now, without waiting for the rest of the 7 days: its data, files, apps and members go, and all its backups are deleted too. This can't be undone.`,
    button,
  };
}

// Delete confirmation for a database. With the flag off, or no project known for it, it is the confirmation it
// always was. With the flag on it waits for the project's databases, read afresh; with two or more it names the
// database that goes and what stays, and asks for that database's name, not the project's.
export function DeleteDatabaseModal({
  open,
  project,
  legacyMessage,
  onClose,
  onConfirm,
  loading,
}: DeleteDatabaseModalProps) {
  const found = useDatabaseSiblings(project.projectId, open);
  const atOnce = isRestoreInterrupted(project);
  const [deleteBackups, setDeleteBackups] = useState(false);
  const [deleteNow, setDeleteNow] = useState(false);
  const [withoutBackup, setWithoutBackup] = useState(false);
  const failure = project.failureMessage?.includes(LAST_BACKUP_FAILED) ? project.failureMessage : undefined;
  // The choices are made again each time the window opens.
  useEffect(() => {
    if (!open) {
      setDeleteBackups(false);
      setDeleteNow(false);
      setWithoutBackup(false);
    }
  }, [open]);
  // Deleting the backups too needs no last backup, so there is nothing to choose then.
  const offered = failure !== undefined && !deleteBackups && !deleteNow;
  const lastBackup = offered ? <LastBackupChoice checked={withoutBackup} onChange={setWithoutBackup} failure={failure} /> : null;
  const chosen = offered && withoutBackup ? { withoutLastBackup: true as const } : {};
  if (found.state === 'loading' || found.state === 'error') {
    return (
      <Unknown
        open={open}
        onClose={onClose}
        failed={found.state === 'error'}
        retry={found.state === 'error' ? found.retry : undefined}
      />
    );
  }
  if (found.state === 'ready' && found.siblings.others.length > 0) {
    const { siblings } = found;
    return (
      <ConfirmModal
        open={open}
        onClose={onClose}
        onConfirm={() => onConfirm({ lastDatabase: false, confirmDeleteBackups: deleteBackups, ...chosen })}
        title={`Delete database ${siblings.self.name}`}
        message={severalMessage(siblings, project.projectId, atOnce ? 'stopped restore' : 'wait')}
        confirmText={siblings.self.name}
        confirmLabel="Delete database"
        destructive
        loading={loading}
      >
        <div className="space-y-3">
          <BackupsChoice checked={deleteBackups} onChange={setDeleteBackups} leavesApps mysql={isMySQLProject(project)} />
          {lastBackup}
        </div>
      </ConfirmModal>
    );
  }
  const last = found.state === 'ready';
  const siblings = last ? found.siblings : undefined;
  const onlyThisOne = siblings !== undefined && siblings.waiting.length > 0;
  const waited = atOnce ? `This permanently deletes "${project.projectId}" now. ${STOPPED_RESTORE_DELETE}` : legacyMessage;
  const words = lastWording(project, siblings, deleteNow, waited);
  const told = (backups: boolean) => (last ? { lastDatabase: true, confirmDeleteBackups: backups } : { confirmDeleteBackups: backups });
  return (
    // A fresh window per timing: what was typed for one choice does not confirm the other.
    <ConfirmModal
      key={deleteNow ? 'now' : 'wait'}
      open={open}
      onClose={onClose}
      onConfirm={() => onConfirm(deleteNow ? { ...told(true), deleteNow: true } : { ...told(deleteBackups), ...chosen })}
      title={words.title}
      message={words.message}
      confirmText={project.projectId}
      confirmLabel={words.button}
      destructive
      loading={loading}
    >
      <div className="space-y-3">
        {!atOnce && <TimingChoice now={deleteNow} onChange={setDeleteNow} />}
        <BackupsChoice checked={deleteNow || deleteBackups} onChange={setDeleteBackups} leavesApps={deleteNow && onlyThisOne} mysql={isMySQLProject(project)} locked={deleteNow} />
        {lastBackup}
      </div>
    </ConfirmModal>
  );
}

interface DeleteScheduledNowModalProps {
  readonly open: boolean;
  readonly project: DatabaseInstance;
  readonly onClose: () => void;
  // lastDatabase is what this window told the person, so the server refuses when it is no longer so.
  readonly onConfirm: (told: { readonly lastDatabase?: boolean }) => void;
  readonly loading: boolean;
}

// Ends the 7-day wait of a database that is scheduled for deletion. As above, what goes depends on whether other
// databases of the project stay, so nothing can be confirmed until they are known.
export function DeleteScheduledNowModal({ open, project, onClose, onConfirm, loading }: DeleteScheduledNowModalProps) {
  const found = useDatabaseSiblings(project.projectId, open);
  if (found.state === 'loading' || found.state === 'error') {
    return <Unknown open={open} onClose={onClose} failed={found.state === 'error'} retry={found.state === 'error' ? found.retry : undefined} />;
  }
  const siblings = found.state === 'ready' ? found.siblings : undefined;
  const words = scheduledWording(project.projectId, siblings);
  return (
    <ConfirmModal
      open={open}
      onClose={onClose}
      onConfirm={() => onConfirm(siblings ? { lastDatabase: siblings.others.length === 0 } : {})}
      title={words.title}
      message={words.message}
      confirmText={project.projectId}
      confirmLabel={words.button}
      destructive
      loading={loading}
    />
  );
}

interface UnknownProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly failed: boolean;
  readonly retry?: () => void;
}

// Shown while the project's databases are not known: nothing can be confirmed, because what goes depends on them.
function Unknown({ open, ...rest }: Readonly<UnknownProps>) {
  return open ? <UnknownDialog {...rest} /> : null;
}

function UnknownDialog({ onClose, failed, retry }: Readonly<Omit<UnknownProps, 'open'>>) {
  const dialog = useRef<HTMLDialogElement>(null);
  // showModal puts the dialog in the browser's top layer over a dimmed backdrop and keeps focus inside it.
  useEffect(() => {
    const element = dialog.current;
    if (!element) return undefined;
    if (!element.open) element.showModal();
    return () => element.close();
  }, []);
  // Escape did nothing here before, and still does nothing: only Cancel leaves. A browser lets a page block Escape's
  // cancel once per interaction, so a close that follows while the modal is still open is undone. A close event
  // that arrives while the dialog is open again is a late one from StrictMode's close and reopen, and means nothing.
  const keepOpen = (event: SyntheticEvent) => event.preventDefault();
  const closed = () => {
    const element = dialog.current;
    if (element && !element.open && element.isConnected) element.showModal();
  };
  return (
    <dialog
      ref={dialog}
      onCancel={keepOpen}
      onClose={closed}
      aria-label="Delete database"
      data-testid="delete-database-unknown"
      className="w-full max-w-md space-y-4 rounded-xl border border-border-primary bg-surface-card p-6 text-text-primary backdrop:bg-black/60"
    >
      <h3 className="text-lg font-semibold text-text-primary">Delete database</h3>
      {failed ? (
        <p role="alert" className="text-sm text-red-400">
          The project&apos;s databases could not be read, so what a delete would remove is not
          known. Try again.
        </p>
      ) : (
        <p className="text-sm text-text-secondary">Reading the project&apos;s databases...</p>
      )}
      <div className="flex gap-3 justify-end">
        <Button type="button" variant="secondary" onClick={onClose}>
          Cancel
        </Button>
        {failed && retry && (
          <Button type="button" onClick={retry}>
            Try again
          </Button>
        )}
      </div>
    </dialog>
  );
}

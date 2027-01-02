import { useRef, useState } from 'react';
import type { ReadersChoice } from '../../../../api/liveCollections';
import { useSetReaders } from '../../../../hooks/useLiveCollections';
import { usePermissionDocument } from '../../../../hooks/usePermissions';
import { serverErrorMessage, serverErrorStatus } from '../../../../utils/serverError';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { READERS_TEXT, readRulesAsText, readersOf, writeRulesOf, type Readers } from './readers';

const NOTE: Partial<Record<Readers, string>> = {
  nobody: 'No rule: browsers and signed-in users get nothing. Only a secret key reads it.',
  users: 'Every signed-in user reads every document in it, not only their own.',
};

// A choice that opens the collection to more people, or removes rules written by hand, is asked about first.
function question(asked: ReadersChoice, name: string) {
  if (asked === 'users') {
    return { confirmLabel: 'Allow signed-in users', title: `Let every signed-in user read ${name}?`, message: `Everyone who signs in to your app will read the declared fields of every document in ${name}, not only their own, and receive its changes.` };
  }
  return asked === 'public'
    ? { confirmLabel: 'Make public', title: `Let anyone read ${name}?`, message: `Anyone who has the public key, signed in or not, will read the declared fields of every document in ${name} and receive its changes.` }
    : { confirmLabel: 'Remove read rules', title: `Remove the custom read rules of ${name}?`, message: 'The rules written through the API are deleted. Afterwards only a secret key reads it.' };
}

// A 409 is a project that is paused or busy: say that nothing changed and who
// can still read, so nobody takes a collection for closed.
function refusedText(error: unknown, current: Readers) {
  const reason = serverErrorMessage(error, 'The read rule was not saved');
  if (serverErrorStatus(error) !== 409) return reason;
  return `Not changed, who can read is still: ${READERS_TEXT[current]}. ${reason}. Try again when the project is running and no other operation is under way.`;
}

// Who reads one live collection. The page sends the choice and shows what the
// server holds; it never works out which rules to change.
export function ReadRule({ projectId, table, name }: { readonly projectId: string; readonly table: string; readonly name: string }) {
  const doc = usePermissionDocument(projectId, true, true);
  const set = useSetReaders(projectId, name);
  const [asking, setAsking] = useState<ReadersChoice | null>(null);
  const [notChanged, setNotChanged] = useState<string | null>(null);
  const [reading, setReading] = useState(false);
  // Counts the choices made and the questions closed, so a read that ends after either sends nothing.
  const turn = useRef(0);
  // The read rules the person saw when choosing.
  const seen = useRef('');

  if (doc.isError) return <span role="alert" className="text-xs text-bad-text">{serverErrorMessage(doc.error, 'The read rule could not be read')}</span>;
  if (!doc.data) return <span className="text-xs text-text-tertiary">Reading the rule…</span>;
  const current = readersOf(doc.data, table);
  const offered: readonly Readers[] = current === 'custom' ? ['nobody', 'custom'] : ['nobody', 'users', 'public'];
  const writes = writeRulesOf(doc.data, table);
  const send = (choice: ReadersChoice) => set.mutate(choice, { onSettled: () => setAsking(null) });
  const close = () => {
    turn.current += 1;
    setAsking(null);
  };
  const choose = (choice: ReadersChoice) => {
    turn.current += 1;
    setNotChanged(null);
    seen.current = readRulesAsText(doc.data, table);
    if (choice === 'public' || current === 'custom' || (choice === 'users' && current === 'nobody')) setAsking(choice);
    else void confirm(choice);
  };
  // The server replaces every read rule with the choice, so the rules are read again and compared first.
  // "Nobody" opens nothing and is sent at once.
  const confirm = async (choice: ReadersChoice) => {
    if (choice === 'nobody') {
      send(choice);
      return;
    }
    const mine = turn.current;
    setReading(true);
    const fresh = await doc.refetch();
    setReading(false);
    if (mine !== turn.current) return;
    if (!fresh.isError && readRulesAsText(fresh.data, table) === seen.current) {
      send(choice);
      return;
    }
    close();
    setNotChanged(fresh.isError
      ? `Not changed. ${serverErrorMessage(fresh.error, 'The read rule could not be read')}`
      : `Not changed: somebody else changed who can read ${name} in the meantime. The list shows it as it is now.`);
  };
  const words = question(asking ?? 'public', name);

  return (
    <div className="space-y-1">
      <label className="flex flex-wrap items-center gap-2 text-xs text-text-secondary">
        Who can read{' '}
        <select className="inp" aria-label={`Who can read ${name}`} value={current} disabled={set.isPending}
          onChange={(event) => choose(event.target.value as ReadersChoice)}>
          {offered.map((value) => <option key={value} value={value}>{READERS_TEXT[value]}</option>)}
        </select>
      </label>
      {NOTE[current] && <p className="text-xs text-warn-text">{NOTE[current]}</p>}
      {writes.length > 0 && <p className="text-xs text-text-tertiary">Write rules also exist: {writes.join(', ')}. This choice does not change them.</p>}
      {set.isError && <p role="alert" className="text-xs text-bad-text">{refusedText(set.error, current)}</p>}
      {notChanged && <p role="alert" className="text-xs text-bad-text">{notChanged}</p>}
      <ConfirmModal open={asking !== null} onClose={close} onConfirm={() => confirm(asking ?? 'nobody')} loading={set.isPending || reading} focusCancel
        confirmLabel={words.confirmLabel} title={words.title} message={words.message} />
    </div>
  );
}

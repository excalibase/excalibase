import { useState } from 'react';
import { useDocumentCollections } from '../../../../hooks/useDocuments';
import { useDeclaredCollections, useLiveCheck, useSwitchOff } from '../../../../hooks/useLiveCollections';
import { useProjectGate, useProjectRead } from '../../../../hooks/useProjectGate';
import type { DeclaredCollection, LiveCheck } from '../../../../api/liveCollections';
import { canBeDeclared, NAME_RULE } from '../../../../utils/collectionFields';
import { serverErrorMessage } from '../../../../utils/serverError';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { SidePanel } from '../../../ui/SidePanel';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { EmptyNote, LoadingRows, ROW_CARD } from '../ProjectPage';
import { FieldsForm } from './FieldsForm';
import { ReadRule } from './ReadRule';
import { SwitchOnForm } from './SwitchOnForm';

interface Row {
  readonly name: string;
  readonly live: boolean;
  readonly exists: boolean;
}

// Every collection of the database, and every declared one that is gone.
function rowsOf(existing: readonly string[], declared: readonly string[]): Row[] {
  return [...new Set([...existing, ...declared])].sort((a, b) => a.localeCompare(b))
    .map((name) => ({ name, live: declared.includes(name), exists: existing.includes(name) }));
}

// What keeps the first collection from being switched on.
const standsInTheWay = (check: LiveCheck) => check.sqlTables.length + check.sqlFunctions.length + check.edgeTables.length > 0;

function SqlInUse({ check }: { readonly check: LiveCheck }) {
  return (
    <>
      {check.sqlTables.length > 0 && <p>Tables: {check.sqlTables.join(', ')}</p>}
      {check.sqlFunctions.length > 0 && <p>Tracked functions: {check.sqlFunctions.join(', ')}</p>}
      {check.edgeTables.length > 0 && <p>Tables an edge function made: {check.edgeTables.join(', ')}. They hold that function&apos;s data.</p>}
    </>
  );
}

// Said before the last live collection goes off: it could not be switched on again.
function LastOffWarning({ check }: { readonly check: LiveCheck }) {
  return (
    <div role="alert" className="space-y-1 break-words rounded-lg border border-warn-border bg-warn-surface p-3 text-[13px] max-h-60 overflow-auto" data-testid="last-off-warning">
      <p className="font-semibold">It cannot be switched on again while this project has:</p>
      <SqlInUse check={check} />
      <p>Its fields can be changed without switching it off. To be able to switch it off and on, switch a second collection on first and keep that one on.</p>
    </div>
  );
}

function Blocked({ check }: { readonly check: LiveCheck }) {
  return (
    <div role="alert" className="rounded-lg border border-warn-border bg-warn-surface p-3 text-[13px]" data-testid="live-blocked">
      <p className="font-semibold">Live collections cannot be switched on yet: this project&apos;s API still serves SQL.</p>
      <SqlInUse check={check} />
      <p>The first collection would take all of these out of the API.</p>
      <p>{check.advice}.</p>
    </div>
  );
}

interface RowProps {
  readonly projectId: string;
  readonly database: string;
  readonly row: Row;
  readonly blocked: boolean;
  readonly onSwitch: (row: Row) => void;
  readonly onFields: (name: string) => void;
}

function CollectionRow({ projectId, database, row, blocked, onSwitch, onFields }: RowProps) {
  const usable = canBeDeclared(row.name);
  return (
    <li className={`${ROW_CARD} space-y-2`} data-testid={`live-row-${row.name}`}>
      <div className="flex items-center gap-3">
        <code className="min-w-0 flex-1 truncate text-[13px]">{row.name}</code>
        <span className="text-xs text-text-secondary">{row.live ? 'Live' : 'Off'}</span>
        {row.live && row.exists && <button type="button" className="btn" aria-label={`Fields of ${row.name}`} onClick={() => onFields(row.name)}>Fields</button>}
        <button type="button" className={row.live ? 'btn' : 'pri'} aria-label={`Switch ${row.live ? 'off' : 'on'} ${row.name}`}
          disabled={!row.live && (blocked || !usable)} onClick={() => onSwitch(row)}>
          {row.live ? 'Switch off' : 'Switch on'}
        </button>
      </div>
      {!usable && <p className="text-xs text-text-tertiary">This name cannot be switched on. {NAME_RULE} Copy the documents to a collection with such a name.</p>}
      {row.live && !row.exists && <p className="text-xs text-warn-text">This collection was dropped. Switch it off.</p>}
      {row.live && <ReadRule projectId={projectId} table={`${database}.${row.name}`} name={row.name} />}
    </li>
  );
}

interface CollectionsProps {
  readonly projectId: string;
  readonly check: LiveCheck;
  readonly declared: readonly DeclaredCollection[];
  /** the lists are being read again; recheck reads them. */
  readonly checking: boolean;
  readonly recheck: () => void;
}

function Collections({ projectId, check, declared, checking, recheck }: CollectionsProps) {
  const existing = useDocumentCollections(projectId, check.database);
  const switchOff = useSwitchOff(projectId);
  const [turningOn, setTurningOn] = useState<string | null>(null);
  const [turningOff, setTurningOff] = useState<string | null>(null);
  const [editing, setEditing] = useState<string | null>(null);
  if (existing.isError) return <ErrorState title="The collections could not be read" onRetry={() => void existing.refetch()}>{serverErrorMessage(existing.error, 'Nothing was changed.')}</ErrorState>;
  if (!existing.data) return <LoadingRows label="Loading collections" />;
  const rows = rowsOf(existing.data.filter((c) => c.type !== 'view').map((c) => c.name), declared.map((c) => c.name));
  const edited = declared.find((c) => c.name === editing);
  const blocked = declared.length === 0 && standsInTheWay(check);
  const last = declared.length === 1;
  // A table may have been made, or another collection switched off, since the page read the lists.
  const askOff = (name: string) => { recheck(); setTurningOff(name); };
  return (
    <>
      {blocked && <Blocked check={check} />}
      {switchOff.isError && <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(switchOff.error, 'It was not switched off')}</p>}
      {rows.length === 0 && <EmptyNote>No collections yet. Create one under Database, then switch it on here.</EmptyNote>}
      <ul className="space-y-2">
        {rows.map((row) => <CollectionRow key={row.name} projectId={projectId} database={check.database} row={row} blocked={blocked}
          onSwitch={(r) => (r.live ? askOff : setTurningOn)(r.name)} onFields={setEditing} />)}
      </ul>
      <SidePanel open={turningOn !== null} onClose={() => setTurningOn(null)} title={`Switch on ${turningOn ?? ''}`} width="w-[32rem]">
        {turningOn && <SwitchOnForm key={turningOn} projectId={projectId} database={check.database} name={turningOn} first={declared.length === 0}
          isSetUp={check.realtimeSetUp} onDone={() => setTurningOn(null)} />}
      </SidePanel>
      <SidePanel open={edited !== undefined} onClose={() => setEditing(null)} title={`Fields of ${editing ?? ''}`} width="w-[32rem]">
        {edited && <FieldsForm key={edited.name} projectId={projectId} database={check.database} collection={edited} onDone={() => setEditing(null)} />}
      </SidePanel>
      <ConfirmModal open={turningOff !== null} onClose={() => setTurningOff(null)} destructive confirmLabel="Switch off" loading={switchOff.isPending}
        confirmDisabled={checking}
        onConfirm={() => switchOff.mutate(turningOff ?? '', { onSettled: () => setTurningOff(null) })}
        title={`Switch off ${turningOff ?? ''}?`}
        message={`Subscribers stop receiving its changes, it leaves the API and its rules, for reading and writing, are removed. The documents stay.${last ? ' It is the last live collection, so the API serves SQL tables again.' : ''}`}>
        {last && standsInTheWay(check) && <LastOffWarning check={check} />}
      </ConfirmModal>
    </>
  );
}

const liveText = (names: readonly string[]) => (names.length === 0 ? 'No collection is live.' : `Live: ${names.join(', ')}`);

// The live collections of a DocumentDB project (EXC-1372).
export function LiveCollections({ projectId }: { readonly projectId: string }) {
  const { allowed, reason } = useProjectGate(projectId, 'admin', 'switching live collections');
  const { ask } = useProjectRead(projectId, 'viewer');
  const check = useLiveCheck(projectId, allowed);
  const declared = useDeclaredCollections(projectId, ask);
  const failed = check.error ?? declared.error;
  return (
    <section className="space-y-3" data-testid="live-collections" aria-label="Collections">
      <h2 className="text-sm font-semibold">Collections</h2>
      <p className="text-xs text-text-secondary">A live collection is served by the API and sends its changes to subscribers. A secret key sees every declared field.</p>
      {reason && <p data-testid="role-reason" className="text-xs text-text-tertiary">{reason}</p>}
      {failed && <ErrorState title="Live collections could not be read" onRetry={() => { if (allowed) void check.refetch(); void declared.refetch(); }}>{serverErrorMessage(failed, 'Nothing was changed; try again in a moment.')}</ErrorState>}
      {!allowed && !failed && declared.data && <p className="text-[13px]" data-testid="live-names">{liveText(declared.data.map((c) => c.name))}</p>}
      {allowed && !failed && (!check.data || !declared.data) && <LoadingRows label="Loading collections" />}
      {allowed && !failed && check.data && declared.data && <Collections projectId={projectId} check={check.data} declared={declared.data}
        checking={check.isFetching || declared.isFetching}
        recheck={() => { void check.refetch(); void declared.refetch(); }} />}
    </section>
  );
}

import { useEffect, useRef, useState } from 'react';
import { toast } from 'sonner';
import { nextMigrationVersion, useApplyMigration, useMigrations, usePlanMigration, type MigrationRecord, type MigrationRequest } from '../../../../hooks/useMigrations';
import type { HeldQuery } from '../../../../hooks/useSchemaQuery';
import { serverErrorMessage } from '../../../../utils/serverError';
import { formatInstant } from '../../../../utils/instant';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { Badge } from '../../../ui/v2/Badge';
import type { DatabaseInstance } from '../../../../types';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { EmptyView, ListLoading, LoadFailed, ViewHead } from './MoreParts';
import { MigrationForm } from './MigrationForm';
import { useAccountNames } from '../app/useAccountNames';
import type { NameOf } from '../app/deployRows';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';
import { useProjectGate, useProjectRead } from '../../../../hooks/useProjectGate';

const DEFAULT_SQL = `-- Example: add a new table
CREATE TABLE IF NOT EXISTS orders (
  id SERIAL PRIMARY KEY,
  user_id INTEGER NOT NULL,
  total NUMERIC(10,2) NOT NULL,
  created_at TIMESTAMPTZ DEFAULT NOW()
);`;

type Outcome = { readonly ok: boolean; readonly text: string } | null;

function StatusBadge({ status }: { readonly status: MigrationRecord['status'] }) {
  if (status === 'APPLIED') return <Badge tone="ok">Applied</Badge>;
  if (status === 'RUNNING') return <Badge tone="warn">Running</Badge>;
  return <Badge tone="bad">Failed</Badge>;
}

// A migration still RUNNING has no end time yet: its list row shows when it started, and no duration.
const whenOf = (m: MigrationRecord) => (m.status === 'RUNNING' ? `Started ${formatInstant(m.startedAt)}` : formatInstant(m.appliedAt));
const durationOf = (m: MigrationRecord) => (m.status === 'RUNNING' ? '' : `${m.executionTimeMs}ms`);

// Says, once, how each migration that was RUNNING on the previous read ended.
function useAnnounceEnded(history: readonly MigrationRecord[]) {
  const running = useRef<Map<string, string>>(new Map());
  useEffect(() => {
    const before = running.current;
    const now = new Map<string, string>();
    for (const m of history) {
      if (m.status === 'RUNNING') now.set(m.id, m.version);
      else if (before.has(m.id)) (m.status === 'APPLIED' ? toast.success : toast.error)(`${m.version} ${m.status === 'APPLIED' ? 'applied' : 'failed'}`);
    }
    running.current = now;
  }, [history]);
}

function History({ migrations, nameOf }: { readonly migrations: readonly MigrationRecord[]; readonly nameOf: NameOf }) {
  return (
    <div className={tableWrap}>
      <table className={tableClass}>
        <thead><tr className={headRow}>{['Version', 'Name', 'Status', 'Applied at', 'Applied by', 'Duration', 'Checksum'].map((h) => <th key={h} className={th}>{h}</th>)}</tr></thead>
        <tbody>
          {migrations.map((m) => (
            <tr key={m.id}>
              <td className={`${td} font-mono font-semibold text-purple-400`}>{m.version}</td>
              <td className={`${td} text-text-primary`}>{m.name}{m.description && <span className="block text-xs text-text-tertiary">{m.description}</span>}</td>
              <td className={td}><StatusBadge status={m.status} /></td>
              <td className={`${td} text-text-tertiary`}>{whenOf(m)}</td>
              <td className={`${td} text-text-tertiary`}>{m.appliedBy ? (nameOf(m.appliedBy) ?? 'Another account') : ''}</td>
              <td className={`${td} text-text-tertiary`}>{durationOf(m)}</td>
              <td className={`${td} font-mono text-xs text-text-tertiary`}>{m.checksum?.slice(0, 8)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// The schema changes applied to the database, in order. Nothing runs until the person confirms the version by name.
export function MigrationsView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const list = useMigrations(projectId);
  const read = useProjectRead(projectId, 'developer');
  const { reason } = useProjectGate(projectId, 'developer', 'seeing migrations');
  const nameOf = useAccountNames(projectId);
  const { mutate: apply, isPending: applying, reset: resetApply } = useApplyMigration(projectId);
  const { mutate: plan, isPending: reviewing, reset: resetPlan } = usePlanMigration(projectId);
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState<MigrationRequest>({ version: '', name: '', description: '', sql: DEFAULT_SQL });
  const [held, setHeld] = useState<HeldQuery | null>(null);
  const [reviewed, setReviewed] = useState<MigrationRequest | null>(null);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [outcome, setOutcome] = useState<Outcome>(null);
  const submission = useRef(0);

  const history = list.data ?? [];
  useAnnounceEnded(history);
  const forget = () => { submission.current += 1; resetPlan(); setHeld(null); setReviewed(null); };
  const edit = (changes: Partial<MigrationRequest>) => { submission.current += 1; setForm({ ...form, ...changes }); setHeld(null); setReviewed(null); };
  const openForm = () => { forget(); resetApply(); setRefusal(null); setOutcome(null); setForm({ version: nextMigrationVersion(history), name: '', description: '', sql: DEFAULT_SQL }); setOpen(true); };
  const closeForm = () => { forget(); setOpen(false); };

  const applyNow = (request: MigrationRequest) => {
    setHeld(null);
    setReviewed(null);
    apply(request, {
      onSuccess: (record) => {
        if (record.status === 'APPLIED') {
          const text = `${record.version} applied in ${record.executionTimeMs}ms`;
          setOutcome({ ok: true, text });
          toast.success(text);
          setOpen(false);
        } else if (record.status === 'RUNNING') {
          // 202: the migration goes on in the background, whether or not this page stays open.
          setOutcome({ ok: true, text: `${record.version} is running. It keeps running if you leave this page; the list below updates when it ends.` });
          setOpen(false);
        } else setOutcome({ ok: false, text: record.errorMessage ?? 'The migration failed' });
      },
      onError: (error) => setOutcome({ ok: false, text: serverErrorMessage(error, 'The migration was not applied') }),
    });
  };

  const submit = () => {
    setRefusal(null);
    setOutcome(null);
    const request = form;
    const ticket = ++submission.current;
    plan(request, {
      onSuccess: (item) => {
        if (ticket !== submission.current) return;
        if (item.state === 'applied') setRefusal(`${item.version} is already applied. Pick a new version.`);
        else if (item.state === 'drifted') setRefusal(`${item.version} was applied with different SQL. An applied migration is never edited: add a new version.`);
        else if (item.state === 'outcome unknown') setRefusal(`${item.version} may or may not have been applied by an earlier run, and the database cannot say which right now. Try again later. If it stays so, look at your schema and data: if the change is not there, pick a new version.`);
        else if (item.advice?.some((finding) => finding.severity !== 'note')) { setHeld({ text: request.sql, advice: item.advice, safeQuery: item.safeSql }); setReviewed(request); }
        else setReviewed(request);
      },
      onError: (error) => { if (ticket === submission.current) setOutcome({ ok: false, text: serverErrorMessage(error, 'The migration could not be checked') }); },
    });
  };

  if (read.blocked) return <EmptyView testId="migrations-page" title="Migrations are not shown for your role">{reason}</EmptyView>;
  if (list.isPending) return <ListLoading />;
  if (list.isError) return <LoadFailed what="migrations" error={list.error} onRetry={() => { void list.refetch(); }} />;
  return (
    <div data-testid="migrations-page">
      <ViewHead title="Migrations" description="The schema changes applied to this database, in order. An applied migration is never edited."
        action={<RoleGate projectId={projectId} need="developer" what="applying migrations" quiet><button type="button" className="pri" disabled={open} onClick={openForm}>New migration</button></RoleGate>} />
      <RoleReason projectId={projectId} need="developer" what="applying migrations" />
      {outcome && (outcome.ok
        ? <output className="mb-3 block rounded-lg border border-ok-border bg-ok-surface px-3 py-2 text-sm text-ok-text">{outcome.text}</output>
        : <p role="alert" className="mb-3 break-words rounded-lg border border-bad-border bg-bad-surface px-3 py-2 text-sm text-bad-text">{outcome.text}</p>)}
      {open && <MigrationForm form={form} held={held} refusal={refusal} busy={reviewing || applying} onChange={edit} onSubmit={submit} onCancel={closeForm}
        onRunAnyway={() => reviewed && applyNow(reviewed)} onDismissAdvice={() => { setHeld(null); setReviewed(null); }} />}
      <p className="mb-2 text-xs text-text-tertiary">{history.filter((m) => m.status === 'APPLIED').length} applied</p>
      {history.length === 0 ? <EmptyView title="No migrations applied yet">Choose New migration to apply the first one.</EmptyView> : <History migrations={history} nameOf={nameOf} />}
      <ConfirmModal open={reviewed !== null && held === null} onClose={() => setReviewed(null)} onConfirm={() => { if (reviewed) applyNow(reviewed); }} title="Apply migration" confirmLabel="Apply migration" loading={applying}
        message={`Apply ${reviewed?.version} (${reviewed?.name}) to this database now? It runs once and cannot be undone from here.`} />
    </div>
  );
}

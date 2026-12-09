import { useRef, useState } from 'react';
import { useRouteProjectId } from '../hooks/useRouteProjectId';
import { useMigrations, useApplyMigration, usePlanMigration, nextMigrationVersion, type MigrationRequest } from '../hooks/useMigrations';
import { SqlAdvicePanel } from '../components/sql/SqlAdvicePanel';
import type { HeldQuery } from '../hooks/useSchemaQuery';
import { CheckCircle, XCircle, Clock, ArrowUpDown, Plus, X } from 'lucide-react';
import { serverErrorMessage } from '../utils/serverError';
import { formatInstant } from '../utils/instant';
import { PageHeader } from '../components/ui/v2/PageParts';
import { useStudioV2 } from '../hooks/useDeploymentMode';

interface StatusBadgeProps {
  readonly status: string;
}

function StatusBadge({ status }: StatusBadgeProps) {
  if (status === 'APPLIED') return (
    <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded text-xs bg-green-900/20 text-green-400 border border-green-500/30">
      <CheckCircle className="w-3 h-3" /> Applied
    </span>
  );
  return (
    <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded text-xs bg-red-900/20 text-red-400 border border-red-500/30">
      <XCircle className="w-3 h-3" /> Failed
    </span>
  );
}

const DEFAULT_SQL = `-- Example: add a new table
CREATE TABLE IF NOT EXISTS orders (
  id SERIAL PRIMARY KEY,
  user_id INTEGER NOT NULL,
  total NUMERIC(10,2) NOT NULL,
  created_at TIMESTAMPTZ DEFAULT NOW()
);`;

export function MigrationsPage() {
  const { enabled: v2 } = useStudioV2();
  const projectId = useRouteProjectId();

  const { data: migrations = [], isLoading } = useMigrations(projectId);
  const { mutate: apply, isPending: isApplying, reset } = useApplyMigration(projectId);
  const { mutate: plan, isPending: isReviewing, reset: resetReview } = usePlanMigration(projectId);
  const isPending = isApplying || isReviewing;
  const [held, setHeld] = useState<HeldQuery | null>(null);
  const [reviewed, setReviewed] = useState<MigrationRequest | null>(null);
  const [refusal, setRefusal] = useState<string | null>(null);
  const submission = useRef(0);

  const [showForm, setShowForm] = useState(false);
  const [form, setForm] = useState<MigrationRequest>({
    version: '',
    name: '',
    description: '',
    sql: DEFAULT_SQL,
  });
  const [toast, setToast] = useState<{ msg: string; ok: boolean } | null>(null);

  const nextVersion = nextMigrationVersion(migrations);

  function closeForm() {
    submission.current += 1;
    resetReview();
    setHeld(null);
    setShowForm(false);
  }

  function editForm(changes: Partial<MigrationRequest>) {
    submission.current += 1;
    setForm({ ...form, ...changes });
    setHeld(null);
  }

  function openForm() {
    submission.current += 1;
    setForm({ version: nextVersion, name: '', description: '', sql: DEFAULT_SQL });
    reset();
    resetReview();
    setHeld(null);
    setRefusal(null);
    setShowForm(true);
  }

  function submit() {
    if (!form.version.trim() || !form.name.trim() || !form.sql.trim()) return;
    setHeld(null);
    setRefusal(null);
    const request = form;
    const ticket = ++submission.current;
    plan(request, {
      onSuccess: (item) => {
        if (ticket !== submission.current) return;
        if (item.state === 'applied') setRefusal(`${item.version} is already applied. Pick a new version.`);
        else if (item.state === 'drifted') setRefusal(`${item.version} was applied with different SQL. An applied migration is never edited: add a new version.`);
        else if (item.advice?.some((finding) => finding.severity !== 'note')) { setReviewed(request); setHeld({ text: request.sql, advice: item.advice, safeQuery: item.safeSql }); }
        else applyNow(request);
      },
      onError: (e: unknown) => ticket === submission.current && showToast(serverErrorMessage(e, 'The migration could not be checked') || 'Request failed', false),
    });
  }

  function showToast(msg: string, ok: boolean) {
    setToast({ msg, ok });
    setTimeout(() => setToast(null), 5000);
  }

  function applyNow(request: MigrationRequest) {
    setHeld(null);
    apply(request, {
      onSuccess: (record) => {
        if (record.status === 'APPLIED') {
          showToast(`${record.version} applied in ${record.executionTimeMs}ms`, true);
          setShowForm(false);
        } else {
          showToast(record.errorMessage ?? 'Migration failed', false);
        }
      },
      onError: (e: unknown) => showToast(serverErrorMessage(e, 'The migration was not applied') || 'Request failed', false),
    });
  }

  const newMigration = projectId && (
    <button
      onClick={openForm}
      className="inline-flex items-center gap-2 px-4 py-2 bg-accent-primary hover:bg-accent-primary-hover text-white text-sm font-medium rounded-lg transition-colors"
    >
      <Plus className="w-4 h-4" /> New Migration
    </button>
  );

  return (
    <div data-testid="migrations-page" className="max-w-5xl mx-auto space-y-6">
      {v2
        ? <PageHeader title="Migrations" description="The schema changes applied to this database, in order." actions={newMigration} />
        : <div className="flex justify-end">{newMigration}</div>}

      {toast && (
        <div className={`p-3 rounded-lg text-sm border ${toast.ok ? 'bg-green-900/20 border-green-500/30 text-green-400' : 'bg-red-900/20 border-red-500/30 text-red-400'}`}>
          {toast.msg}
        </div>
      )}

      <div className="bg-surface-card border border-border-primary rounded-xl overflow-hidden">
        <div className="px-6 py-4 border-b border-border-primary flex items-center gap-2">
          <ArrowUpDown className="w-4 h-4 text-text-tertiary" />
          <span className="text-sm font-semibold text-text-primary">Migration History</span>
          <span className="ml-auto text-xs text-text-tertiary">{migrations.filter((m) => m.status === 'APPLIED').length} applied</span>
        </div>

        {isLoading && (
          <div className="p-12 text-center text-text-secondary text-sm">Loading…</div>
        )}
        {!isLoading && migrations.length === 0 && (
          <div className="p-12 text-center text-text-secondary text-sm">
            {projectId ? 'No migrations applied yet. Click "New Migration" to get started.' : 'Select an instance above.'}
          </div>
        )}
        {!isLoading && migrations.length > 0 && (
          <div className={v2 ? 'overflow-x-auto' : undefined}>
          <table className="w-full text-sm">
            <thead>
              <tr className="text-text-tertiary border-b border-border-primary bg-bg-secondary text-left">
                <th className="px-6 py-3 font-medium">Version</th>
                <th className="px-6 py-3 font-medium">Name</th>
                <th className="px-6 py-3 font-medium">Status</th>
                <th className="px-6 py-3 font-medium">Applied At</th>
                <th className="px-6 py-3 font-medium">Applied by</th>
                <th className="px-6 py-3 font-medium">Duration</th>
                <th className="px-6 py-3 font-medium">Checksum</th>
              </tr>
            </thead>
            <tbody>
              {migrations.map((m) => (
                <tr key={m.id} className="border-b border-border-primary last:border-0 hover:bg-surface-hover transition-colors">
                  <td className="px-6 py-4 font-mono text-accent-primary font-semibold">{m.version}</td>
                  <td className="px-6 py-4 text-text-primary">
                    {m.name}
                    {m.description && <p className="text-text-tertiary text-xs mt-0.5">{m.description}</p>}
                  </td>
                  <td className="px-6 py-4"><StatusBadge status={m.status} /></td>
                  <td className="px-6 py-4 text-text-tertiary">{formatInstant(m.appliedAt)}</td>
                  <td className="px-6 py-4 text-text-tertiary">{m.appliedBy ?? ''}</td>
                  <td className="px-6 py-4 text-text-tertiary">
                    <span className="inline-flex items-center gap-1">
                      <Clock className="w-3 h-3" />{m.executionTimeMs}ms
                    </span>
                  </td>
                  <td className="px-6 py-4 font-mono text-text-tertiary text-xs">{m.checksum?.slice(0, 8)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          </div>
        )}
      </div>

      {showForm && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60">
          <div className="bg-surface-card border border-border-primary rounded-xl w-full max-w-2xl mx-4 shadow-2xl">
            <div className="flex items-center justify-between px-6 py-4 border-b border-border-primary">
              <h2 className="text-sm font-semibold text-text-primary">Apply Migration — {projectId}</h2>
              <button onClick={closeForm} className="text-text-tertiary hover:text-text-primary">
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="p-6 space-y-4">
              <div className={v2 ? 'grid grid-cols-1 gap-4 sm:grid-cols-2' : 'grid grid-cols-2 gap-4'}>
                <div>
                  <label htmlFor="migration-version" className="text-xs text-text-secondary mb-1 block">Version *</label>
                  <input
                    id="migration-version"
                    value={form.version}
                    onChange={(e) => editForm({ version: e.target.value })}
                    placeholder="e.g. V3"
                    className="w-full px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm focus:outline-none focus:ring-2 focus:ring-accent-primary"
                  />
                </div>
                <div>
                  <label htmlFor="migration-name" className="text-xs text-text-secondary mb-1 block">Name *</label>
                  <input
                    id="migration-name"
                    value={form.name}
                    onChange={(e) => editForm({ name: e.target.value })}
                    placeholder="e.g. add_orders_table"
                    className="w-full px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm focus:outline-none focus:ring-2 focus:ring-accent-primary"
                  />
                </div>
              </div>
              <div>
                <label htmlFor="migration-desc" className="text-xs text-text-secondary mb-1 block">Description</label>
                <input
                  id="migration-desc"
                  value={form.description}
                  onChange={(e) => editForm({ description: e.target.value })}
                  placeholder="Optional description"
                  className="w-full px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm focus:outline-none focus:ring-2 focus:ring-accent-primary"
                />
              </div>
              <div>
                <label htmlFor="migration-sql" className="text-xs text-text-secondary mb-1 block">SQL *</label>
                <textarea
                  id="migration-sql"
                  value={form.sql}
                  onChange={(e) => editForm({ sql: e.target.value })}
                  placeholder="ALTER TABLE orders ADD COLUMN shipped_at timestamptz;"
                  rows={10}
                  className="w-full px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent-primary resize-none"
                />
              </div>
              {refusal && <p role="alert" className="text-sm text-red-400">{refusal}</p>}
              {held && (
                <SqlAdvicePanel
                  held={held}
                  onUseSafe={(safe) => editForm({ sql: safe })}
                  onRunAnyway={() => reviewed && applyNow(reviewed)}
                  onDismiss={() => setHeld(null)}
                />
              )}
            </div>
            <div className="flex items-center justify-end gap-3 px-6 py-4 border-t border-border-primary">
              <button
                onClick={closeForm}
                className="px-4 py-2 text-text-secondary hover:text-text-primary text-sm transition-colors"
              >
                Cancel
              </button>
              <button
                onClick={submit}
                disabled={isPending || !form.version.trim() || !form.name.trim() || !form.sql.trim()}
                className="px-4 py-2 bg-accent-primary hover:bg-accent-primary-hover disabled:opacity-50 text-white text-sm font-medium rounded-lg transition-colors"
              >
                {isPending ? 'Working…' : 'Apply Migration'}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}

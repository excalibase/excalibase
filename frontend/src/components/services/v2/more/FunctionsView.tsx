import { useState } from 'react';
import { useCreateFunction, useDropFunction, useFunctions } from '../../../../hooks/useSchema';
import { usePermissionDocument } from '../../../../hooks/usePermissions';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { FunctionApiAccess } from '../../../permissions/FunctionApiAccess';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import { Badge } from '../../../ui/v2/Badge';
import { isMySQLProject } from '../../../../utils/engine';
import type { FunctionInfo } from '../../../../types/schema';
import type { DatabaseInstance } from '../../../../types';
import { ActionError, DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, formCard, mono, useSingleFlight } from './MoreParts';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';

const signature = (fn: FunctionInfo) => `${fn.name}(${fn.argTypes})`;
const BLANK = { name: '', language: 'plpgsql', returnType: 'void', args: '', body: '', volatility: 'VOLATILE' };

function NewFunctionForm({ projectId, onDone }: { readonly projectId: string; readonly onDone: () => void }) {
  const create = useCreateFunction(projectId);
  const [f, setF] = useState(BLANK);
  const once = useSingleFlight();
  const ready = f.name.trim() !== '' && f.body.trim() !== '';
  const set = (changes: Partial<typeof BLANK>) => setF({ ...f, ...changes });
  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    once((done) => create.mutate({ name: f.name.trim(), language: f.language, returnType: f.returnType, args: f.args || undefined, body: f.body, volatility: f.volatility }, { onSuccess: onDone, onSettled: done }));
  };
  return (
    <form onSubmit={submit} className={`${formCard} mb-3`} aria-label="New function">
      <Field id="fn-name" label="Function name"><input id="fn-name" className={INPUT_CLASS} value={f.name} placeholder="order_total" onChange={(e) => set({ name: e.target.value })} /></Field>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field id="fn-lang" label="Language"><select id="fn-lang" className={INPUT_CLASS} value={f.language} onChange={(e) => set({ language: e.target.value })}><option value="plpgsql">PL/pgSQL</option><option value="sql">SQL</option></select></Field>
        <Field id="fn-return" label="Returns"><input id="fn-return" className={INPUT_CLASS} value={f.returnType} placeholder="numeric" onChange={(e) => set({ returnType: e.target.value })} /></Field>
      </div>
      <Field id="fn-args" label="Arguments"><input id="fn-args" className={`${INPUT_CLASS} font-mono`} value={f.args} placeholder="p_name text, p_age integer" onChange={(e) => set({ args: e.target.value })} /></Field>
      <Field id="fn-vol" label="Volatility"><select id="fn-vol" className={INPUT_CLASS} value={f.volatility} onChange={(e) => set({ volatility: e.target.value })}>{['VOLATILE', 'STABLE', 'IMMUTABLE'].map((v) => <option key={v}>{v}</option>)}</select></Field>
      <Field id="fn-body" label="Function body"><textarea id="fn-body" rows={8} className={`${INPUT_CLASS} font-mono`} value={f.body} placeholder={"BEGIN\n  RETURN 'hello';\nEND;"} onChange={(e) => set({ body: e.target.value })} /></Field>
      <ActionError error={create.error} fallback="The function was not created" />
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={!ready || create.isPending}>{create.isPending ? 'Creating…' : 'Create function'}</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
    </form>
  );
}

function PostgresFunctions({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const list = useFunctions(projectId);
  const drop = useDropFunction(projectId);
  // Tracking decides whether a function is reachable through the API (EXC-370).
  const { canDevelop } = useProjectRole(projectId);
  const { data: permissionDoc } = usePermissionDocument(projectId, canDevelop);
  const [creating, setCreating] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const [dropping, setDropping] = useState<{ name: string; argTypes: string } | null>(null);
  const once = useSingleFlight();
  const confirmDrop = () => dropping && once((done) => drop.mutate(dropping, { onSuccess: () => setDropping(null), onSettled: done }));

  if (list.isPending) return <ListLoading />;
  if (list.isError) return <LoadFailed what="functions" error={list.error} onRetry={() => { void list.refetch(); }} />;
  return (
    <div data-testid="functions-page">
      <ViewHead title="Functions" description="Functions and procedures defined in this database." action={<RoleGate projectId={projectId} need="developer" what="changing functions" quiet><button type="button" className="pri" disabled={creating} onClick={() => setCreating(true)}>New function</button></RoleGate>} />
      {creating && <NewFunctionForm projectId={projectId} onDone={() => setCreating(false)} />}
      <RoleReason projectId={projectId} need="developer" what="changing functions" />
      {list.data.length === 0 && !creating && <EmptyView title="No functions yet">Write one in plain SQL or PL/pgSQL and call it from your queries.</EmptyView>}
      <ul className="space-y-2">
        {list.data.map((fn) => {
          const full = `${fn.schema || 'public'}.${fn.name}`;
          return (
            <li key={signature(fn)} data-testid={`fn-${fn.name}`} className="rounded-lg border border-border-primary bg-bg-secondary">
              <div className="flex items-center justify-between gap-2 px-3 py-2.5">
                <button type="button" className="flex min-w-0 flex-1 flex-wrap items-center gap-2 text-left" aria-expanded={open === signature(fn)} onClick={() => setOpen(open === signature(fn) ? null : signature(fn))}>
                  <span className="text-sm font-medium text-text-primary">{signature(fn)}</span>
                  <span className="text-xs text-text-tertiary">→ {fn.returnType}</span>
                  <Badge>{fn.language}</Badge><Badge>{fn.volatility}</Badge>
                </button>
                <RoleGate projectId={projectId} need="developer" what="changing functions" quiet>
                  <button type="button" className={dangerLink} aria-label={`Drop ${signature(fn)}`} onClick={() => setDropping({ name: fn.name, argTypes: fn.argTypes })}>Drop</button>
                </RoleGate>
              </div>
              {canDevelop && permissionDoc && (
                <FunctionApiAccess projectId={projectId} fn={fn} tracked={permissionDoc.functions.find((t) => t.function === full)} roles={permissionDoc.functionPermissions.filter((p) => p.function === full).map((p) => p.role)} />
              )}
              {open === signature(fn) && <pre className={`${mono} max-h-64 overflow-auto border-t border-border-primary p-3`}>{fn.definition}</pre>}
            </li>
          );
        })}
      </ul>
      <DropConfirm open={dropping !== null} title="Drop function" confirmLabel="Drop function" message={`Drop "${dropping?.name}(${dropping?.argTypes ?? ''})"? Anything that calls it fails afterwards. This cannot be undone.`}
        pending={drop.isPending} error={drop.error} reset={drop.reset} onConfirm={confirmDrop} onClose={() => setDropping(null)} />
    </div>
  );
}

// ADR 0036/0041: a MySQL function returns one scalar, and API permissions apply to rows.
export function FunctionsView({ project }: { readonly project: DatabaseInstance }) {
  if (!isMySQLProject(project)) return <PostgresFunctions project={project} />;
  return (
    <EmptyView testId="mysql-functions-notice" title="Tracked functions are not offered on MySQL">
      MySQL functions return scalars, and API permissions apply to rows, so a MySQL function cannot be served through the API. Create and call functions in the SQL editor, or serve the data through a table or view.
    </EmptyView>
  );
}

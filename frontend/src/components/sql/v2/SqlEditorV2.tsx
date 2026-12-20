import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useParams } from 'react-router-dom';
import { Loader2, Play, Plus, X } from 'lucide-react';
import { EditorView, keymap } from '@codemirror/view';
import { Compartment, EditorState, Prec } from '@codemirror/state';
import { sql } from '@codemirror/lang-sql';
import { oneDark } from '@codemirror/theme-one-dark';
import { basicSetup } from 'codemirror';
import { useAdvisedQuery, useTables } from '../../../hooks/useSchema';
import { useInstance } from '../../../hooks/useProvisioning';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { isMySQLProject } from '../../../utils/engine';
import { sqlDialectFor } from '../../../utils/engineSql';
import { serverErrorMessage } from '../../../utils/serverError';
import { cn } from '../../../utils/cn';
import type { QueryResult } from '../../../types/schema';
import { useAuthStore } from '../../../stores/auth-store';
import { ResultPanel } from '../ResultPanel';
import { SqlAdvicePanel } from '../SqlAdvicePanel';
import { BackfillPanel } from '../BackfillPanel';
import type { StartBackfill } from '../../../types/backfill';
import { selectedOrWhole } from '../../../utils/editorSelection';
import { SqlEngineNote } from '../SqlEngineNote';
import { SqlHistory } from './SqlHistory';
import { SqlSidebar } from './SqlSidebar';
import { loadHistory, loadTabs, MAX_HISTORY, saveHistory, saveTabs, selectAllFrom, type SqlScope, type SqlTab } from './sqlStorage';
import { PAGE_TITLE_CLASS } from '../../ui/v2/pageStyles';

const EDITOR_THEME = EditorView.theme({
  '&': { height: '220px', fontSize: '14px' },
  '.cm-scroller': { overflow: 'auto' },
});

interface RoleState {
  readonly isLoading: boolean;
  readonly failed: boolean;
  readonly canDevelop: boolean;
  readonly role: string | null;
}

// Why Run is off, or null when it is on (or the role is still loading). A role that could not be read turns it off too.
function readOnlyReason({ isLoading, failed, canDevelop, role }: RoleState): string | null {
  if (isLoading || canDevelop) return null;
  if (failed) return "We couldn't load your role on this project, so running SQL is turned off. Reload the page to try again.";
  if (role === 'viewer') return 'You are a Viewer on this project. Running SQL needs the Developer role or above.';
  return 'Your role on this project does not allow running SQL. It needs the Developer role or above.';
}

// The project's SQL editor: tables and history beside a tabbed editor, with the result under it.
// embedded: inside the database panel's Data tab, whose own list of tables stands in for the sidebar.
export function SqlEditorV2({ embedded = false }: { readonly embedded?: boolean } = {}) {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const userId = useAuthStore((state) => state.user?.id ?? 'anonymous');
  // Another person or project starts from its own tabs and history, not from the ones on screen.
  return <SqlWorkbench key={`${userId}/${projectId}`} projectId={projectId} scope={{ userId, projectId }} embedded={embedded} />;
}

function SqlWorkbench({ projectId, scope, embedded }: { readonly projectId: string; readonly scope: SqlScope; readonly embedded: boolean }) {
  const [tabs, setTabs] = useState<SqlTab[]>(() => loadTabs(scope));
  const [activeTabId, setActiveTabId] = useState(() => tabs[0]?.id ?? '1');
  const [history, setHistory] = useState<string[]>(() => loadHistory(scope));
  const editorHost = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const language = useRef(new Compartment());
  const resultArea = useRef<HTMLDivElement>(null);
  const [runsShown, setRunsShown] = useState(0);
  const execute = useAdvisedQuery(projectId);
  const tables = useTables(projectId);
  const { data: project } = useInstance(projectId);
  const role = useProjectRole(projectId);
  const { canDevelop } = role;
  const mysql = isMySQLProject(project);
  const dialect = sqlDialectFor(project);
  const activeTab = tabs.find((tab) => tab.id === activeTabId) ?? tabs[0];
  const blocked = readOnlyReason(role);
  const canRun = canDevelop && !execute.isPending;
  const backfills = canDevelop;
  const [backfillOffer, setBackfillOffer] = useState<StartBackfill | null>(null);
  const [historyOpen, setHistoryOpen] = useState(false);

  const schemaMap = useMemo(() => Object.fromEntries((tables.data ?? []).map((table) => [table.name, [] as string[]])), [tables.data]);

  const updateTabs = useCallback((change: (previous: SqlTab[]) => SqlTab[]) => {
    setTabs((previous) => {
      const next = change(previous);
      saveTabs(scope, next);
      return next;
    });
  }, [scope]);

  const showResult = useCallback((result: QueryResult) => {
    setRunsShown((count) => count + 1);
    updateTabs((previous) => previous.map((tab) => (tab.id === activeTabId ? { ...tab, result, content: view.current?.state.doc.toString() ?? tab.content } : tab)));
  }, [activeTabId, updateTabs]);

  // A run's answer, or the warning that holds it back, is brought into view: under the editor it can start below the fold.
  useEffect(() => {
    if (runsShown > 0 || execute.held) resultArea.current?.scrollIntoView?.({ block: 'nearest' });
  }, [runsShown, execute.held]);

  const runHandlers = {
    onSuccess: showResult,
    onError: (err: unknown) => showResult({ columns: [], rows: [], error: serverErrorMessage(err, 'The query could not run') }),
  };

  const runRef = useRef<() => void>(() => undefined);
  runRef.current = () => {
    const editor = view.current;
    if (!editor || !canRun) return;
    const { from, to } = editor.state.selection.main;
    const text = (from < to ? editor.state.sliceDoc(from, to) : editor.state.doc.toString()).trim();
    if (!text) {
      showResult({ columns: [], rows: [], error: 'Write a query first' });
      return;
    }
    setHistory((previous) => {
      const next = [text, ...previous.filter((query) => query !== text)].slice(0, MAX_HISTORY);
      saveHistory(scope, next);
      return next;
    });
    execute.run(text, runHandlers);
  };

  useEffect(() => {
    if (!editorHost.current) return undefined;
    const editor = new EditorView({
      parent: editorHost.current,
      state: EditorState.create({
        doc: activeTab?.content ?? '',
        extensions: [
          basicSetup,
          language.current.of(sql({ dialect, schema: schemaMap })),
          oneDark,
          EditorView.contentAttributes.of({ 'aria-label': 'SQL query' }),
          // Ahead of basicSetup, whose Mod-Enter inserts a blank line.
          Prec.highest(keymap.of([{ key: 'Mod-Enter', run: () => { runRef.current(); return true; } }])),
          EDITOR_THEME,
          EditorView.updateListener.of((update) => {
            if (!update.docChanged) return;
            const content = update.state.doc.toString();
            setTabs((previous) => previous.map((tab) => (tab.id === activeTabId ? { ...tab, content } : tab)));
          }),
        ],
      }),
    });
    view.current = editor;
    return () => editor.destroy();
    // The editor is rebuilt for another tab; the tab's text is read once, on that rebuild.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeTabId]);

  // A changed table list only swaps the completion, so the cursor and undo history stay.
  useEffect(() => {
    view.current?.dispatch({ effects: language.current.reconfigure(sql({ dialect, schema: schemaMap })) });
  }, [schemaMap, dialect]);

  const replaceText = (text: string) => {
    const editor = view.current;
    if (!editor) return;
    editor.dispatch({ changes: { from: 0, to: editor.state.doc.length, insert: text } });
    editor.focus();
  };

  const addTab = () => {
    const id = String(Date.now());
    updateTabs((previous) => [...previous, { id, title: `Query ${previous.length + 1}`, content: '', result: null }]);
    setActiveTabId(id);
  };

  const closeTab = (id: string) => {
    if (tabs.length === 1) return;
    const remaining = tabs.filter((tab) => tab.id !== id);
    updateTabs(() => remaining);
    if (activeTabId === id) setActiveTabId(remaining[0].id);
  };

  const clearHistory = () => {
    setHistory([]);
    saveHistory(scope, []);
  };

  const runButton = (
    <button type="button" onClick={() => runRef.current()} disabled={!canRun} data-testid="run-query-btn" className="pri">
      {execute.isPending ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" /> : <Play className="h-4 w-4" aria-hidden="true" />}
      Run <kbd className="text-xs opacity-80">Ctrl+Enter</kbd>
    </button>
  );
  return (
    <div className={embedded ? 'flex min-w-0 flex-1 flex-col' : 'space-y-4'} data-testid="sql-editor-v2-page">
      {embedded ? (
        <div className="flex flex-wrap items-center gap-2 border-b border-border-primary px-3.5 py-2.5">
          <span className="font-semibold">SQL editor</span>
          <span title="Access rules do not apply here" className="rounded-full border border-warn-border bg-warn-surface px-2 py-0.5 text-xs text-warn-text">Runs as the database owner</span>
          <SqlEngineNote mysql={mysql} />
          <span className="ml-auto flex flex-wrap gap-2">
            <select aria-label="Start a query from a table" className="inp" value="" onChange={(event) => event.target.value && replaceText(selectAllFrom(event.target.value, mysql))}>
              <option value="">Start from a table…</option>
              {(tables.data ?? []).map((table) => <option key={`${table.schema}.${table.name}`} value={table.name}>{table.name}</option>)}
            </select>
            <button type="button" className="btn" aria-expanded={historyOpen} onClick={() => setHistoryOpen((open) => !open)}>History</button>
            {runButton}
          </span>
        </div>
      ) : (
        <header className="flex flex-wrap items-end justify-between gap-2">
          <div>
            <h1 className={PAGE_TITLE_CLASS}>SQL editor</h1>
            <p className="text-sm text-text-secondary">Run SQL against this project&apos;s database. Select text to run only that part.</p>
          </div>
          <SqlEngineNote mysql={mysql} />
        </header>
      )}
      {embedded && historyOpen && <SqlHistory history={history} onPick={(query) => { replaceText(query); setHistoryOpen(false); }} onClear={clearHistory} />}
      <div className={embedded ? 'flex min-w-0 flex-1 flex-col' : 'flex flex-col gap-4 lg:flex-row'}>
        {!embedded && (
          <SqlSidebar
            tables={tables.data}
            tablesError={tables.error ? serverErrorMessage(tables.error, 'The tables could not be loaded') : null}
            history={history}
            onPickTable={(name) => replaceText(selectAllFrom(name, mysql))}
            onPickHistory={replaceText}
            onClearHistory={clearHistory}
          />
        )}
        <section aria-label="Editor" className={embedded ? 'min-w-0 flex-1 space-y-3 p-3.5' : 'min-w-0 flex-1 space-y-3'}>
          <div className="flex items-center border-b border-border-primary">
            <div role="tablist" aria-label="Queries" className="flex min-w-0 overflow-x-auto" data-testid="sql-tabs">
              {tabs.map((tab) => (
                <div key={tab.id} className={cn('flex items-center border-b-2', tab.id === activeTabId ? 'border-purple-500' : 'border-transparent')}>
                  <button type="button" role="tab" aria-selected={tab.id === activeTabId} onClick={() => setActiveTabId(tab.id)}
                    className={cn('whitespace-nowrap px-3 py-2 text-sm', tab.id === activeTabId ? 'text-text-primary' : 'text-text-secondary hover:text-text-primary')}>
                    {tab.title}
                  </button>
                  {tabs.length > 1 && (
                    <button type="button" aria-label={`Close ${tab.title}`} onClick={() => closeTab(tab.id)} className="mr-1 rounded p-1 text-text-tertiary hover:bg-surface-hover">
                      <X className="h-3 w-3" aria-hidden="true" />
                    </button>
                  )}
                </div>
              ))}
            </div>
            <button type="button" aria-label="New query" onClick={addTab} className="p-2 text-text-tertiary hover:text-text-primary">
              <Plus className="h-4 w-4" aria-hidden="true" />
            </button>
          </div>
          <div className="overflow-hidden rounded-lg border border-border-primary">
            <div ref={editorHost} data-testid="sql-editor" />
          </div>
          <div className="flex flex-wrap items-center gap-3">
            {!embedded && runButton}
            {blocked && <p data-testid="sql-readonly" className="text-xs text-text-secondary">{blocked}</p>}
          </div>
          <div ref={resultArea} className="space-y-3 empty:hidden">
            {execute.held && (
              <SqlAdvicePanel
                held={execute.held}
                onUseSafe={(safeQuery) => { execute.dismiss(); replaceText(safeQuery); }}
                onRunAnyway={() => execute.runHeld(runHandlers)}
                onDismiss={execute.dismiss}
                onRunAsBackfill={backfills ? (offer) => { execute.dismiss(); setBackfillOffer(offer); } : undefined}
              />
            )}
            <div aria-live="polite">{activeTab?.result && <ResultPanel result={activeTab.result} />}</div>
          </div>
          {backfills && <BackfillPanel projectId={projectId} getSql={() => selectedOrWhole(view.current)} offer={backfillOffer} />}
          {embedded && <p className="text-xs text-text-tertiary">Select text to run only that part.</p>}
        </section>
      </div>
    </div>
  );
}

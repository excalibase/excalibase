import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  APP_TAIL, fetchApps, fetchAppLines, fetchDatabaseLines, fetchFunctionIds, fetchFunctionLines,
  type AppRef, type SourceAnswer,
} from '../api/allLogs';
import { addLines, matchesText, orderLines, type LogLine, type RawLine } from '../utils/logMerge';
import { serverErrorMessage } from '../utils/serverError';
import { keptFor, TIME_RANGES } from './useLogExplorer';

// A project may have many functions and apps: read this many, a few at a time, and say how many were left out.
export const MAX_SOURCES_READ = 12;
export const MAX_PARALLEL_READS = 4;
export const FOLLOW_INTERVAL_MS = 5000;
const TERM_DEBOUNCE_MS = 400;
const MAX_SERVER_TERM = 200;

export const ALL_SOURCES = 'all';
const DATABASE = 'database';
// When no database line states a time, follow asks from a little before the last read: the store gets lines late.
const UNTIMED_FOLLOW_OVERLAP_MS = 60_000;

export type SourceState = 'loading' | 'ok' | 'failed' | 'refused' | 'notOffered';

export interface SourceStatus {
  readonly id: string;
  readonly label: string;
  readonly state: SourceState;
  readonly message?: string;
  readonly notes: readonly string[];
}

export interface SourceOption {
  readonly id: string;
  readonly label: string;
}

interface Options {
  readonly projectId: string;
  readonly hasDatabase: boolean;
  readonly allowed: boolean;
}

interface Target {
  readonly id: string;
  readonly label: string;
  readonly read: (signal: AbortSignal, sinceMs: number, cursor?: string) => Promise<SourceAnswer>;
}

const isRefusal = (error: unknown) => (error as { response?: { status?: number } })?.response?.status === 403;
const dropped = (signal: AbortSignal) => signal.aborted;

// Runs the reads a few at a time; stops starting new ones once the run is dropped.
async function inGroups<T>(items: readonly T[], size: number, signal: AbortSignal, run: (item: T) => Promise<void>) {
  let next = 0;
  const worker = (): Promise<void> => {
    if (next >= items.length || dropped(signal)) return Promise.resolve();
    const item = items[next];
    next += 1;
    return run(item).then(worker);
  };
  await Promise.all(Array.from({ length: Math.min(size, items.length) }, worker));
}

export function useAllLogs({ projectId, hasDatabase, allowed }: Options) {
  const [rangeLabel, setRangeLabel] = useState(TIME_RANGES[0].label);
  const [text, setText] = useState('');
  const [sourceId, setSourceId] = useState(ALL_SOURCES);
  const [follow, setFollow] = useState(false);
  const [visible, setVisible] = useState(() => !document.hidden);
  const [term, setTerm] = useState('');
  const [held, setHeld] = useState<ReadonlyMap<string, LogLine>>(new Map());
  const [statuses, setStatuses] = useState<readonly SourceStatus[]>([]);
  const [options, setOptions] = useState<readonly SourceOption[]>([]);
  const [omitted, setOmitted] = useState(0);
  const [loading, setLoading] = useState(false);
  const [leftOut, setLeftOut] = useState(0);

  const range = TIME_RANGES.find((r) => r.label === rangeLabel) ?? TIME_RANGES[0];
  const heldRef = useRef<ReadonlyMap<string, LogLine>>(new Map());
  const runRef = useRef(0);
  const controllerRef = useRef<AbortController | null>(null);
  const targetsRef = useRef<readonly Target[]>([]);
  const cursorsRef = useRef(new Map<string, string>());
  // Where the next follow tick asks the database from; undefined until a read answered.
  const databaseAfterRef = useRef<number | undefined>(undefined);
  const droppedRef = useRef(new Set<string>());
  const termRef = useRef('');
  const ranTermRef = useRef('');
  termRef.current = term;

  useEffect(() => {
    const timer = setTimeout(() => setTerm(text.trim().length <= MAX_SERVER_TERM ? text.trim() : ''), TERM_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [text]);

  useEffect(() => {
    const onVisibility = () => setVisible(!document.hidden);
    document.addEventListener('visibilitychange', onVisibility);
    return () => document.removeEventListener('visibilitychange', onVisibility);
  }, []);

  // keepNotes keeps a source's earlier notes and adds to them: a follow read cannot say again what the first one found.
  const putStatus = useCallback((run: number, next: SourceStatus, keepNotes = false) => {
    if (run !== runRef.current) return;
    setStatuses((all) => {
      const before = all.find((s) => s.id === next.id);
      const merged = keepNotes && before ? { ...next, notes: [...new Set([...before.notes, ...next.notes])] } : next;
      return before ? all.map((s) => (s.id === next.id ? merged : s)) : [...all, merged];
    });
  }, []);

  const putLines = useCallback((run: number, id: string, label: string, lines: readonly RawLine[]) => {
    if (run !== runRef.current) return;
    const added = addLines(heldRef.current, id, label, lines);
    heldRef.current = added.held;
    added.dropped.forEach((key) => droppedRef.current.add(key));
    droppedRef.current.forEach((key) => { if (added.held.has(key)) droppedRef.current.delete(key); });
    setHeld(added.held);
    setLeftOut(droppedRef.current.size);
  }, []);

  const readTarget = useCallback(async (run: number, signal: AbortSignal, target: Target, sinceMs: number) => {
    try {
      const answer = await target.read(signal, sinceMs, cursorsRef.current.get(target.id));
      if (signal.aborted || run !== runRef.current) return;
      if (answer.cursor) cursorsRef.current.set(target.id, answer.cursor);
      putLines(run, target.id, target.label, answer.lines);
      const cutOffNote = target.id.startsWith('function:')
        ? 'Cut off: a function keeps only its last 100 lines.'
        : `Cut off: only the app's last ${APP_TAIL} lines were read, so older lines in this range are missing.`;
      const notes: string[] = [];
      if (answer.cutOff) notes.push(cutOffNote);
      if (answer.skipped) notes.push(`Some of this app's lines were left out: it printed faster than Follow could read, so Follow jumped to the newest lines.`);
      putStatus(run, { id: target.id, label: target.label, state: 'ok', notes }, answer.cutOff === undefined);
    } catch (error) {
      if (signal.aborted) return;
      const refused = isRefusal(error);
      putStatus(run, {
        id: target.id, label: target.label, notes: [],
        state: refused ? 'refused' : 'failed',
        message: refused ? `You are not allowed to read the logs of ${target.label}.` : serverErrorMessage(error, `The logs of ${target.label} could not be loaded`),
      });
    }
  }, [putLines, putStatus]);

  const readDatabase = useCallback(async (run: number, signal: AbortSignal, tick = false) => {
    const label = 'Database';
    const after = tick ? databaseAfterRef.current : undefined;
    const startedAt = Date.now();
    try {
      const answer = await fetchDatabaseLines(projectId, range, termRef.current, signal, after);
      ranTermRef.current = termRef.current;
      if (answer.notOffered) {
        putStatus(run, { id: DATABASE, label, state: 'notOffered', message: answer.notOffered, notes: [] });
        return;
      }
      putLines(run, DATABASE, label, answer.lines);
      if (run === runRef.current) {
        const times = answer.lines.flatMap((line) => (line.timeMs === null ? [] : [line.timeMs]));
        databaseAfterRef.current = times.length > 0 ? Math.max(...times, after ?? 0) : after ?? startedAt - UNTIMED_FOLLOW_OVERLAP_MS;
      }
      const notes: string[] = [];
      if (answer.retentionHours && range.hours > answer.retentionHours) {
        notes.push(`The plan keeps logs for ${keptFor(answer.retentionHours)}; this range reaches past that, so only what is kept is shown.`);
      }
      if (answer.lines.length >= range.lines) notes.push(`May be cut off: the database answers at most its last ${range.lines} lines for this range.`);
      putStatus(run, { id: DATABASE, label, state: 'ok', notes }, tick);
    } catch (error) {
      if (signal.aborted) return;
      const refused = isRefusal(error);
      putStatus(run, {
        id: DATABASE, label, notes: [], state: refused ? 'refused' : 'failed',
        message: refused ? 'You are not allowed to read the database logs.' : serverErrorMessage(error, 'The database logs could not be loaded'),
      });
    }
  }, [projectId, range, putLines, putStatus]);

  // Lists the functions and apps the project has; a list that fails or is refused is its own status.
  const listTargets = useCallback(async (run: number, signal: AbortSignal): Promise<Target[]> => {
    const targets: Target[] = [];
    const lists: { id: string; label: string; load: () => Promise<Target[]> }[] = [
      { id: 'functions', label: 'functions', load: async () => (await fetchFunctionIds(projectId, signal)).map((id) => ({
        id: `function:${id}`, label: id, read: (s: AbortSignal, since: number) => fetchFunctionLines(projectId, id, since, s),
      })) },
      { id: 'apps', label: 'apps', load: async () => (await fetchApps(projectId, signal)).map((app: AppRef) => ({
        id: `app:${app.id}`, label: app.name, read: (s: AbortSignal, since: number, cursor?: string) => fetchAppLines(projectId, app.id, since, cursor, s),
      })) },
    ];
    await Promise.all(lists.map(async (list) => {
      try {
        targets.push(...await list.load());
        putStatus(run, { id: list.id, label: list.label, state: 'ok', notes: [] });
      } catch (error) {
        if (signal.aborted) return;
        const refused = isRefusal(error);
        putStatus(run, {
          id: list.id, label: list.label, notes: [], state: refused ? 'refused' : 'failed',
          message: refused ? `You are not allowed to read the logs of ${list.label}.` : serverErrorMessage(error, `The ${list.label} could not be listed`),
        });
      }
    }));
    return targets;
  }, [projectId, putStatus]);

  // A tick reads again what the first read listed; it never lists the functions and apps a second time.
  const load = useCallback(async (run: number, signal: AbortSignal, tick = false) => {
    const sinceMs = Date.now() - range.hours * 3_600_000;
    const wantsAll = sourceId === ALL_SOURCES;
    const jobs: Promise<void>[] = [];
    if (hasDatabase && (wantsAll || sourceId === DATABASE)) jobs.push(readDatabase(run, signal, tick));
    if (wantsAll || sourceId !== DATABASE) {
      jobs.push((async () => {
        const found = tick ? [...targetsRef.current] : await listTargets(run, signal);
        if (signal.aborted || run !== runRef.current) return;
        targetsRef.current = found;
        if (wantsAll && !tick) setOptions((was) => [...was.filter((o) => !/^(function|app):/.test(o.id)), ...found.map((t) => ({ id: t.id, label: t.label }))]);
        const wanted = wantsAll ? found : found.filter((t) => t.id === sourceId);
        const read = wanted.slice(0, MAX_SOURCES_READ);
        setOmitted(wanted.length - read.length);
        await inGroups(read, MAX_PARALLEL_READS, signal, (target) => readTarget(run, signal, target, sinceMs));
      })());
    }
    await Promise.all(jobs);
  }, [range, sourceId, hasDatabase, readDatabase, listTargets, readTarget]);

  // A new project, range or source starts over; the answers still on their way for the old one are dropped.
  useEffect(() => {
    runRef.current += 1;
    const run = runRef.current;
    heldRef.current = new Map();
    setHeld(heldRef.current);
    targetsRef.current = [];
    cursorsRef.current = new Map();
    databaseAfterRef.current = undefined;
    droppedRef.current = new Set();
    setLeftOut(0);
    setStatuses([]);
    setOmitted(0);
    if (!allowed || !projectId) {
      setLoading(false);
      return undefined;
    }
    const controller = new AbortController();
    controllerRef.current = controller;
    setLoading(true);
    load(run, controller.signal).finally(() => { if (run === runRef.current) setLoading(false); });
    return () => controller.abort();
    // `load` is rebuilt for the same inputs this effect lists; the term has its own effect.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [projectId, rangeLabel, sourceId, allowed, hasDatabase]);

  useEffect(() => { setOptions([]); setSourceId(ALL_SOURCES); }, [projectId]);

  // A new search term asks the database again and leaves functions and apps alone.
  useEffect(() => {
    if (!allowed || !hasDatabase || term === ranTermRef.current || (sourceId !== ALL_SOURCES && sourceId !== DATABASE)) return;
    const run = runRef.current;
    const signal = controllerRef.current?.signal;
    if (!signal) return;
    const kept = new Map([...heldRef.current].filter(([, line]) => line.sourceId !== DATABASE));
    heldRef.current = kept;
    setHeld(kept);
    void readDatabase(run, signal);
  }, [term, allowed, hasDatabase, sourceId, readDatabase]);

  // Follow reads again a moment after the last read ended, so a slow source is never asked twice at once.
  useEffect(() => {
    if (!follow || !visible || !allowed || !projectId) return undefined;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const tick = async () => {
      const signal = controllerRef.current?.signal;
      if (signal && !signal.aborted) await load(runRef.current, signal, true);
      if (!stopped) timer = setTimeout(tick, FOLLOW_INTERVAL_MS);
    };
    timer = setTimeout(tick, FOLLOW_INTERVAL_MS);
    return () => { stopped = true; clearTimeout(timer); };
  }, [follow, visible, allowed, projectId, load]);

  const ordered = useMemo(() => orderLines(held), [held]);
  const timed = useMemo(() => ordered.timed.filter((line) => matchesText(line, text.trim())), [ordered, text]);
  const untimed = useMemo(() => ordered.untimed.filter((line) => matchesText(line, text.trim())), [ordered, text]);
  const multiPodSources = useMemo(() => {
    const pods = new Map<string, Set<string>>();
    for (const line of held.values()) if (line.pod) pods.set(line.sourceId, (pods.get(line.sourceId) ?? new Set()).add(line.pod));
    return new Set([...pods].filter(([, set]) => set.size > 1).map(([id]) => id));
  }, [held]);
  const loaded = ordered.timed.length + ordered.untimed.length;
  const sourceOptions = useMemo<SourceOption[]>(() => [
    { id: ALL_SOURCES, label: 'All sources' },
    ...(hasDatabase ? [{ id: DATABASE, label: 'Database' }] : []),
    ...options,
  ], [hasDatabase, options]);

  return {
    controls: { range: rangeLabel, setRange: setRangeLabel, text, setText, sourceId, setSourceId, follow, setFollow },
    ranges: TIME_RANGES,
    sourceOptions,
    statuses,
    timed,
    untimed,
    loaded,
    // Lines were loaded but the text hides all of them, which says nothing about lines that were not loaded.
    filteredOut: text.trim() !== '' && loaded > 0 && timed.length + untimed.length === 0,
    omitted,
    loading,
    leftOut,
    multiPodSources,
  };
}

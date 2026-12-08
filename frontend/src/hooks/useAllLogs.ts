import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  fetchApps, fetchAppLines, fetchDatabaseLines, fetchFunctionIds, fetchFunctionLines,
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
  readonly read: (signal: AbortSignal, sinceMs: number) => Promise<SourceAnswer>;
}

const isRefusal = (error: unknown) => (error as { response?: { status?: number } })?.response?.status === 403;
const dropped = (signal: AbortSignal) => signal.aborted;

// Runs the reads a few at a time; stops starting new ones once the run is dropped.
async function inGroups<T>(items: readonly T[], size: number, signal: AbortSignal, run: (item: T) => Promise<void>) {
  let next = 0;
  const worker = async () => {
    while (next < items.length && !dropped(signal)) {
      const item = items[next];
      next += 1;
      await run(item);
    }
  };
  await Promise.all(Array.from({ length: Math.min(size, items.length) }, worker));
}

export function useAllLogs({ projectId, hasDatabase, allowed }: Options) {
  const [rangeLabel, setRange] = useState(TIME_RANGES[0].label);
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

  const range = TIME_RANGES.find((r) => r.label === rangeLabel) ?? TIME_RANGES[0];
  const heldRef = useRef<ReadonlyMap<string, LogLine>>(new Map());
  const runRef = useRef(0);
  const controllerRef = useRef<AbortController | null>(null);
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

  const putStatus = useCallback((run: number, next: SourceStatus) => {
    if (run !== runRef.current) return;
    setStatuses((all) => (all.some((s) => s.id === next.id) ? all.map((s) => (s.id === next.id ? next : s)) : [...all, next]));
  }, []);

  const putLines = useCallback((run: number, id: string, label: string, lines: readonly RawLine[]) => {
    if (run !== runRef.current) return;
    heldRef.current = addLines(heldRef.current, id, label, lines);
    setHeld(heldRef.current);
  }, []);

  const readTarget = useCallback(async (run: number, signal: AbortSignal, target: Target, sinceMs: number) => {
    try {
      const answer = await target.read(signal, sinceMs);
      putLines(run, target.id, target.label, answer.lines);
      const notes = answer.cutOff
        ? [target.id.startsWith('function:') ? 'Cut off: a function keeps only its last 100 lines.' : 'Cut off: the container has more lines than were read; narrow the range or turn on Follow.']
        : [];
      putStatus(run, { id: target.id, label: target.label, state: 'ok', notes });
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

  const readDatabase = useCallback(async (run: number, signal: AbortSignal) => {
    const label = 'Database';
    try {
      const answer = await fetchDatabaseLines(projectId, range, termRef.current, signal);
      ranTermRef.current = termRef.current;
      if (answer.notOffered) {
        putStatus(run, { id: DATABASE, label, state: 'notOffered', message: answer.notOffered, notes: [] });
        return;
      }
      putLines(run, DATABASE, label, answer.lines);
      const notes: string[] = [];
      if (answer.retentionHours && range.hours > answer.retentionHours) {
        notes.push(`The plan keeps logs for ${keptFor(answer.retentionHours)}; this range reaches past that, so only what is kept is shown.`);
      }
      if (answer.lines.length >= range.lines) notes.push(`May be cut off: the database answers at most its last ${range.lines} lines for this range.`);
      putStatus(run, { id: DATABASE, label, state: 'ok', notes });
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
        id: `app:${app.id}`, label: app.name, read: (s: AbortSignal, since: number) => fetchAppLines(projectId, app.id, since, s),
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

  const load = useCallback(async (run: number, signal: AbortSignal) => {
    const sinceMs = Date.now() - range.hours * 3_600_000;
    const wantsAll = sourceId === ALL_SOURCES;
    const jobs: Promise<void>[] = [];
    if (hasDatabase && (wantsAll || sourceId === DATABASE)) jobs.push(readDatabase(run, signal));
    if (wantsAll || sourceId !== DATABASE) {
      jobs.push((async () => {
        const found = await listTargets(run, signal);
        if (signal.aborted || run !== runRef.current) return;
        if (wantsAll) setOptions((was) => [...was.filter((o) => !/^(function|app):/.test(o.id)), ...found.map((t) => ({ id: t.id, label: t.label }))]);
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

  // Follow reads again on a timer, only while the tab is shown; new lines are merged in, none repeated.
  useEffect(() => {
    if (!follow || !visible || !allowed || !projectId) return undefined;
    const timer = setInterval(() => {
      const signal = controllerRef.current?.signal;
      if (signal && !signal.aborted) void load(runRef.current, signal);
    }, FOLLOW_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [follow, visible, allowed, projectId, load]);

  const ordered = useMemo(() => orderLines(held), [held]);
  const timed = useMemo(() => ordered.timed.filter((line) => matchesText(line, text.trim())), [ordered, text]);
  const untimed = useMemo(() => ordered.untimed.filter((line) => matchesText(line, text.trim())), [ordered, text]);
  const loaded = ordered.timed.length + ordered.untimed.length;
  const sourceOptions = useMemo<SourceOption[]>(() => [
    { id: ALL_SOURCES, label: 'All sources' },
    ...(hasDatabase ? [{ id: DATABASE, label: 'Database' }] : []),
    ...options,
  ], [hasDatabase, options]);

  return {
    controls: { range: rangeLabel, setRange, text, setText, sourceId, setSourceId, follow, setFollow },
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
  };
}

import { describe, test, expect, beforeEach, afterEach, vi } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { useAllLogs, MAX_SOURCES_READ, MAX_PARALLEL_READS } from './useAllLogs';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

const NOW = Date.parse('2026-12-08T10:00:00Z');
const iso = (secondsAgo: number) => new Date(NOW - secondsAgo * 1000).toISOString();
const refusal = (status: number, error: string) => ({ response: { status, data: { error } } });

interface Routes {
  db?: unknown;
  functions?: unknown;
  apps?: unknown;
  fnLogs?: Record<string, unknown>;
  appLogs?: Record<string, unknown>;
}

// Answers by URL; an Error value is thrown, a function value is called with the request config.
function serve(routes: Routes) {
  const answer = (value: unknown, config?: unknown) => {
    const resolved = typeof value === 'function' ? (value as (c: unknown) => unknown)(config) : value;
    if (resolved instanceof Error || (resolved && typeof resolved === 'object' && 'response' in resolved)) throw resolved;
    return { data: resolved };
  };
  vi.mocked(api.get).mockImplementation((async (url: string, config?: unknown) => {
    if (url.startsWith('/provision/p1/logs')) return answer(routes.db ?? { logs: '' }, config);
    if (url === '/projects/p1/functions') return answer(routes.functions ?? [], config);
    if (url === '/projects/p1/apps/') return answer(routes.apps ?? [], config);
    const fn = /^\/projects\/p1\/functions\/([^/]+)\/logs$/.exec(url);
    if (fn) return answer(routes.fnLogs?.[fn[1]] ?? { logs: [] }, config);
    const app = /^\/projects\/p1\/apps\/([^/]+)\/logs$/.exec(url);
    if (app) return answer(routes.appLogs?.[app[1]] ?? { lines: [] }, config);
    throw new Error(`unexpected ${url}`);
  }) as never);
}

const settle = () => act(async () => { await vi.advanceTimersByTimeAsync(0); });
const mount = (options: Partial<Parameters<typeof useAllLogs>[0]> = {}) =>
  renderHook((props) => useAllLogs({ projectId: 'p1', hasDatabase: true, allowed: true, ...props }), { initialProps: options });
const texts = (lines: readonly { text: string }[]) => lines.map((line) => line.text);

describe('useAllLogs', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    vi.mocked(api.get).mockReset();
  });
  afterEach(() => vi.useRealTimers());

  test('puts database, function and app lines in one list by time, each with its source', async () => {
    serve({
      db: { logs: `${iso(30)} UTC [1] LOG: db line\n` },
      functions: [{ id: 'hello' }],
      fnLogs: { hello: { logs: [{ level: 'info', msg: 'fn line', ts: NOW - 20_000 }] } },
      apps: [{ id: 'web', name: 'Web' }],
      appLogs: { web: { lines: [{ pod: 'p', time: iso(10), text: 'app line' }] } },
    });
    const { result } = mount();
    await settle();
    expect(texts(result.current.timed)).toEqual([`${iso(30)} UTC [1] LOG: db line`, 'fn line', 'app line']);
    expect(result.current.timed.map((line) => line.sourceName)).toEqual(['Database', 'hello', 'Web']);
  });

  test('database lines with no time are listed apart and say so', async () => {
    serve({ db: { logs: 'LOG: no time here\n' } });
    const { result } = mount();
    await settle();
    expect(result.current.timed).toEqual([]);
    expect(texts(result.current.untimed)).toEqual(['LOG: no time here']);
  });

  test('a source that fails shows its own reason while the others still show lines', async () => {
    serve({
      db: refusal(503, 'Logs are unavailable'),
      functions: [{ id: 'hello' }],
      fnLogs: { hello: { logs: [{ level: 'info', msg: 'still here', ts: NOW - 1000 }] } },
    });
    const { result } = mount();
    await settle();
    expect(texts(result.current.timed)).toEqual(['still here']);
    const db = result.current.statuses.find((status) => status.id === 'database');
    expect(db).toMatchObject({ state: 'failed', message: 'Logs are unavailable' });
  });

  test('a refusal is named as a refusal, never as no logs', async () => {
    serve({ apps: refusal(403, 'forbidden') });
    const { result } = mount();
    await settle();
    const apps = result.current.statuses.find((status) => status.id === 'apps');
    expect(apps?.state).toBe('refused');
    expect(apps?.message).toMatch(/not allowed to read/i);
  });

  test('does not read the database of a project that has none, or anything when not allowed', async () => {
    serve({});
    mount({ hasDatabase: false });
    await settle();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).startsWith('/provision'))).toBe(false);
    vi.mocked(api.get).mockClear();
    mount({ allowed: false });
    await settle();
    expect(api.get).not.toHaveBeenCalled();
  });

  test('says when the range goes past the plan retention and when the database has no logs to offer', async () => {
    serve({ db: { logs: '', retentionHours: 24 } });
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setRange('7d'); });
    await settle();
    const db = result.current.statuses.find((status) => status.id === 'database');
    expect(db?.notes.join(' ')).toMatch(/keeps logs for 1 day/);
    serve({ db: { logs: '', notOffered: 'logs are not offered here' } });
    await act(async () => { result.current.controls.setRange('1h'); });
    await settle();
    expect(result.current.statuses.find((status) => status.id === 'database')).toMatchObject({ state: 'notOffered' });
  });

  test('says when a function or app answer was cut off', async () => {
    serve({
      functions: [{ id: 'hello' }],
      fnLogs: { hello: { logs: Array.from({ length: 100 }, (_, i) => ({ level: 'info', msg: `l${i}`, ts: NOW - 1000 + i })) } },
      apps: [{ id: 'web', name: 'Web' }],
      appLogs: { web: { lines: Array.from({ length: 1000 }, (_, i) => ({ pod: 'p', time: iso(2000 - i), text: `a${i}` })) } },
    });
    const { result } = mount();
    await settle();
    expect(result.current.statuses.find((s) => s.id === 'function:hello')?.notes.join(' ')).toMatch(/last 100 lines/);
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes.join(' ')).toMatch(/last 1000 lines/);
  });

  test('reads only so many sources, in small groups, and says how many were left out', async () => {
    const functions = Array.from({ length: MAX_SOURCES_READ + 3 }, (_, i) => ({ id: `f${i}` }));
    let running = 0;
    let busiest = 0;
    serve({
      functions,
      fnLogs: new Proxy({}, { get: () => () => { running += 1; busiest = Math.max(busiest, running); return Promise.resolve().then(() => { running -= 1; return { logs: [] }; }); } }),
    });
    const { result } = mount();
    await settle();
    expect(result.current.omitted).toBe(3);
    expect(busiest).toBeLessThanOrEqual(MAX_PARALLEL_READS);
    const read = vi.mocked(api.get).mock.calls.filter(([url]) => /functions\/f\d+\/logs/.test(String(url)));
    expect(read).toHaveLength(MAX_SOURCES_READ);
  });

  test('an answer for a range the person has left is dropped', async () => {
    let release: (value: unknown) => void = () => {};
    const slow = new Promise((resolve) => { release = resolve; });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url.startsWith('/provision/p1/logs?lines=50&since=1h')) { await slow; return { data: { logs: `${iso(5)} UTC old range\n` } }; }
      if (url.startsWith('/provision/p1/logs')) return { data: { logs: `${iso(5)} UTC new range\n` } };
      return { data: [] };
    }) as never);
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setRange('6h'); });
    await settle();
    await act(async () => { release(null); await vi.advanceTimersByTimeAsync(0); });
    expect(result.current.timed.map((line) => line.text)).toEqual([`${iso(5)} UTC new range`]);
  });

  test('an answer for a project the person has left is dropped', async () => {
    let release: (value: unknown) => void = () => {};
    const slow = new Promise((resolve) => { release = resolve; });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url.startsWith('/provision/p1/logs')) { await slow; return { data: { logs: `${iso(5)} UTC from p1\n` } }; }
      return { data: [] };
    }) as never);
    const { result, rerender } = mount();
    await settle();
    rerender({ projectId: 'p2' });
    await act(async () => { release(null); await vi.advanceTimersByTimeAsync(0); });
    expect(result.current.timed).toEqual([]);
  });

  test('polls only while follow is on, adds new lines once, and stops while the tab is hidden', async () => {
    let calls = 0;
    serve({ functions: [{ id: 'hello' }], fnLogs: { hello: () => {
      calls += 1;
      const logs = [{ level: 'info', msg: 'first', ts: NOW - 5000 }];
      if (calls > 1) logs.push({ level: 'info', msg: 'second', ts: NOW - 1000 });
      return { logs };
    } } });
    const { result } = mount();
    await settle();
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toBe(1);
    await act(async () => { result.current.controls.setFollow(true); });
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(texts(result.current.timed)).toEqual(['first', 'second']);
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(texts(result.current.timed)).toEqual(['first', 'second']);
    const before = calls;
    Object.defineProperty(document, 'hidden', { configurable: true, value: true });
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')); });
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toBe(before);
    Object.defineProperty(document, 'hidden', { configurable: true, value: false });
  });

  test('follow asks the database only from its last line (EXC-1266)', async () => {
    let calls = 0;
    serve({ db: () => {
      calls += 1;
      return { logs: calls === 1 ? `${iso(30)} LOG: db line\n` : `${iso(2)} LOG: newer db line\n` };
    } });
    const { result } = mount();
    await settle();
    const asked = () => String(vi.mocked(api.get).mock.calls.filter(([url]) => String(url).startsWith('/provision/p1/logs')).at(-1)?.[0]);
    expect(asked()).not.toContain('after=');
    await act(async () => { result.current.controls.setFollow(true); });
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(asked()).toContain(`after=${NOW - 30_000}`);
    expect(texts(result.current.timed)).toEqual([`${iso(30)} LOG: db line`, `${iso(2)} LOG: newer db line`]);
  });

  test('stops polling when the page closes', async () => {
    serve({ functions: [{ id: 'hello' }] });
    const { result, unmount } = mount();
    await settle();
    await act(async () => { result.current.controls.setFollow(true); });
    unmount();
    vi.mocked(api.get).mockClear();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(api.get).not.toHaveBeenCalled();
  });

  test('the text goes to the database search once typing pauses and filters what is loaded', async () => {
    serve({ db: { logs: `${iso(5)} UTC boom\n${iso(4)} UTC fine\n` } });
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setText('boom'); });
    expect(texts(result.current.timed)).toEqual([`${iso(5)} UTC boom`]);
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('q=boom'))).toBe(false);
    await act(async () => { await vi.advanceTimersByTimeAsync(500); });
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('q=boom'))).toBe(true);
    expect(result.current.filteredOut).toBe(false);
    await act(async () => { result.current.controls.setText('zzz'); });
    expect(result.current.filteredOut).toBe(true);
  });

  test('log text never reaches the console', async () => {
    const spies = (['log', 'warn', 'error', 'info', 'debug'] as const).map((name) => vi.spyOn(console, name));
    serve({ db: { logs: 'SECRET-TOKEN-123 no time\n' }, functions: [{ id: 'hello' }], fnLogs: { hello: refusal(500, 'broken') } });
    mount();
    await settle();
    for (const spy of spies) expect(JSON.stringify(spy.mock.calls)).not.toContain('SECRET-TOKEN-123');
    spies.forEach((spy) => spy.mockRestore());
  });
});

// A fake app that behaves like the server: 200 lines when no tail is sent, at most 1000; a read with no cursor answers
// the newest lines, a read with a cursor the lines strictly after it, oldest first, up to the same limit, and says when more follow.
function fakeApp(all: { pod: string; time: string; text: string }[]) {
  return (config: unknown) => {
    const params = (config as { params?: { since?: string; tail?: number } }).params ?? {};
    const limit = Math.min(params.tail ?? 200, 1000);
    if (params.since === undefined) return { lines: all.slice(-limit), cursor: all.at(-1)?.time };
    const after = all.filter((line) => Date.parse(line.time) > Date.parse(params.since as string));
    const page = after.slice(0, limit);
    return { lines: page, cursor: page.at(-1)?.time ?? params.since, truncated: after.length > page.length };
  };
}
describe('app logs read from the newest end', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    vi.mocked(api.get).mockReset();
  });
  afterEach(() => vi.useRealTimers());

  const lineAt = (n: number) => ({ pod: 'web-1', time: new Date(NOW - 3_000_000 + n * 1000).toISOString(), text: `line ${n}` });

  test('the first read takes the last 1000 lines with no since, so the newest show, and says older ones are missing', async () => {
    const all = Array.from({ length: 1500 }, (_, i) => lineAt(i));
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: fakeApp(all) } });
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setRange('24h'); });
    await settle();
    const first = vi.mocked(api.get).mock.calls.find(([url]) => url === '/projects/p1/apps/web/logs');
    const config = first?.[1] as { params: Record<string, unknown> } | undefined;
    expect(config?.params).toEqual({ tail: 1000 });
    expect(texts(result.current.timed)).toContain('line 1499');
    expect(texts(result.current.timed)).not.toContain('line 100');
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes.join(' ')).toMatch(/last 1000 lines/);
  });

  test('lines older than the range are dropped and a tail that does not reach the range start is not called cut off', async () => {
    const all = [{ pod: 'p', time: iso(7200), text: 'two hours ago' }, { pod: 'p', time: iso(60), text: 'a minute ago' }];
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: fakeApp(all) } });
    const { result } = mount();
    await settle();
    expect(texts(result.current.timed)).toEqual(['a minute ago']);
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes).toEqual([]);
  });

  test('a short tail that starts inside the range is complete, not cut off', async () => {
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: fakeApp([{ pod: 'p', time: iso(120), text: 'one' }, { pod: 'p', time: iso(60), text: 'two' }]) } });
    const { result } = mount();
    await settle();
    expect(texts(result.current.timed)).toEqual(['one', 'two']);
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes).toEqual([]);
  });

  const appReads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects/p1/apps/web/logs').map(([, c]) => (c as { params: { since?: string; tail?: number } }).params);

  test('follow asks from the cursor with a tail and catches a busy app up in the same tick', async () => {
    const all = [lineAt(0), lineAt(1)];
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: fakeApp(all) } });
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setFollow(true); });
    for (let i = 2; i < 1103; i += 1) all.push(lineAt(i));
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(appReads().slice(1)).toEqual([{ since: all[1].time, tail: 1000 }, { since: all[1001].time, tail: 1000 }]);
    expect(texts(result.current.timed)).toContain('line 1102');
    expect(texts(result.current.timed).filter((t) => t === 'line 0')).toHaveLength(1);
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes).toEqual([]);
  });

  test('an app too busy to catch up in three pages jumps to its newest lines and says some were left out', async () => {
    const all = [lineAt(0)];
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: fakeApp(all) } });
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setFollow(true); });
    for (let i = 1; i < 5001; i += 1) all.push(lineAt(i));
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    const reads = appReads().slice(1);
    expect(reads).toHaveLength(4);
    expect(reads.slice(0, 3).every((read) => read.since !== undefined && read.tail === 1000)).toBe(true);
    expect(reads[3]).toEqual({ tail: 1000 });
    expect(texts(result.current.timed)).toContain('line 5000');
    expect(texts(result.current.timed)).toContain('line 3000');
    expect(texts(result.current.timed)).not.toContain('line 3500');
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes.join(' ')).toMatch(/left out/);
    all.push(lineAt(5001));
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(appReads().at(-1)).toEqual({ since: all[5000].time, tail: 1000 });
    expect(texts(result.current.timed)).toContain('line 5001');
  });

  test('a read that is dropped between pages adds nothing', async () => {
    const all = [lineAt(0)];
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: fakeApp(all) } });
    const { result, rerender } = mount();
    await settle();
    await act(async () => { result.current.controls.setFollow(true); });
    for (let i = 1; i < 2500; i += 1) all.push(lineAt(i));
    vi.mocked(api.get).mockClear();
    const inner = fakeApp(all);
    let open: () => void = () => {};
    const gate = new Promise<void>((resolve) => { open = resolve; });
    vi.mocked(api.get).mockImplementation((async (url: string, config: unknown) => {
      if (url !== '/projects/p1/apps/web/logs') return { data: [] };
      await gate;
      return { data: inner(config) };
    }) as never);
    const ticking = vi.advanceTimersByTimeAsync(5_000);
    await settle();
    await act(async () => { rerender({ projectId: 'p2' }); });
    open();
    await act(async () => { await ticking; await vi.advanceTimersByTimeAsync(0); });
    expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects/p1/apps/web/logs')).toHaveLength(1);
    expect(texts(result.current.timed)).not.toContain('line 999');
  });

  test('the same time and text from two pods are two lines, and the page can tell which sources have more than one pod', async () => {
    const time = iso(30);
    serve({ apps: [{ id: 'web', name: 'Web' }], appLogs: { web: { lines: [{ pod: 'web-1', time, text: 'ping' }, { pod: 'web-2', time, text: 'ping' }] } } });
    const { result } = mount();
    await settle();
    expect(result.current.timed).toHaveLength(2);
    expect(result.current.timed.map((line) => line.pod)).toEqual(['web-1', 'web-2']);
    expect([...result.current.multiPodSources]).toEqual(['app:web']);
  });
});

describe('follow ticks', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    vi.mocked(api.get).mockReset();
  });
  afterEach(() => vi.useRealTimers());

  test('the next tick starts only after the last one ended, and only reads what is already listed', async () => {
    let release: () => void = () => {};
    let active = 0;
    let busiest = 0;
    let listed = 0;
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/projects/p1/functions') { listed += 1; return { data: [{ id: 'hello' }] }; }
      if (url.endsWith('/hello/logs')) {
        active += 1;
        busiest = Math.max(busiest, active);
        if (listed > 0 && vi.mocked(api.get).mock.calls.filter(([u]) => String(u).endsWith('/hello/logs')).length > 1) await new Promise<void>((resolve) => { release = resolve; });
        active -= 1;
        return { data: { logs: [] } };
      }
      return { data: [] };
    }) as never);
    const { result } = mount();
    await settle();
    await act(async () => { result.current.controls.setFollow(true); });
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    const reads = vi.mocked(api.get).mock.calls.filter(([u]) => String(u).endsWith('/hello/logs')).length;
    expect(reads).toBe(2);
    expect(busiest).toBe(1);
    await act(async () => { release(); await vi.advanceTimersByTimeAsync(5_000); });
    expect(vi.mocked(api.get).mock.calls.filter(([u]) => String(u).endsWith('/hello/logs'))).toHaveLength(3);
    expect(listed).toBe(1);
  });

  test('a failed tick does not stop the next one, and switching project stops them', async () => {
    let calls = 0;
    serve({ functions: [{ id: 'hello' }], fnLogs: { hello: () => { calls += 1; if (calls === 2) return refusal(500, 'blip'); return { logs: [] }; } } });
    const { result, rerender } = mount();
    await settle();
    await act(async () => { result.current.controls.setFollow(true); });
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(calls).toBe(3);
    rerender({ projectId: 'p2' });
    await settle();
    vi.mocked(api.get).mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('/p1/'))).toBe(false);
  });
});

describe('the kept-lines cap', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    vi.mocked(api.get).mockReset();
  });
  afterEach(() => vi.useRealTimers());

  test('keeps the newest of each list, never drops untimed lines for timed ones, and says how many were left out', async () => {
    const untimed = Array.from({ length: 3002 }, (_, i) => `no time ${i}`).join('\n');
    serve({ db: { logs: `${untimed}\n${iso(5)} UTC timed line\n` } });
    const { result } = mount();
    await settle();
    expect(texts(result.current.timed)).toEqual([`${iso(5)} UTC timed line`]);
    expect(result.current.untimed).toHaveLength(3000);
    expect(result.current.untimed.at(-1)?.text).toBe('no time 3001');
    expect(result.current.leftOut).toBe(2);
  });
});

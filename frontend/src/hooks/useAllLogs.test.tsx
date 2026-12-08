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
  appLogs?: Record<string, unknown[]>;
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
    if (app) {
      const pages = routes.appLogs?.[app[1]] ?? [{ lines: [] }];
      const since = (config as { params?: { since?: string } } | undefined)?.params?.since;
      const asked = vi.mocked(api.get).mock.calls.filter(([u, c]) => u === url && (c as { params?: { since?: string } })?.params?.since === since).length;
      return answer(pages[Math.min(asked - 1, pages.length - 1)], config);
    }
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
      appLogs: { web: [{ lines: [{ pod: 'p', time: iso(10), text: 'app line' }] }] },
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
      appLogs: { web: Array.from({ length: 5 }, (_, i) => ({ lines: [{ pod: 'p', time: iso(100 - i), text: `a${i}` }], cursor: iso(100 - i), truncated: true })) },
    });
    const { result } = mount();
    await settle();
    expect(result.current.statuses.find((s) => s.id === 'function:hello')?.notes.join(' ')).toMatch(/last 100 lines/);
    expect(result.current.statuses.find((s) => s.id === 'app:web')?.notes.join(' ')).toMatch(/cut off/i);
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

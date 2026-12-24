import { describe, test, expect } from 'vitest';
import { addLines, appLineTime, databaseLineTime, matchesText, orderLines, validTime, type LogLine, mergeLogText, newestLogTime } from './logMerge';

const empty = new Map<string, LogLine>();
const add = (...args: Parameters<typeof addLines>) => addLines(...args).held;

describe('log times', () => {
  test('a database line has a time only when its own text states one with a zone', () => {
    expect(databaseLineTime('2026-12-08 10:00:00.250 UTC [1] LOG: ready')).toBe(Date.parse('2026-12-08T10:00:00.250Z'));
    expect(databaseLineTime('2026-12-08T10:00:00+07 LOG: x')).toBe(Date.parse('2026-12-08T10:00:00+07:00'));
    expect(databaseLineTime('2026-12-08 10:00:00 LOG: no zone')).toBeNull();
    expect(databaseLineTime('LOG: no time at all')).toBeNull();
  });

  // The shape the server unwraps a PostgreSQL record into (EXC-1080): time, zone, pid, severity, message.
  test('an unwrapped database record has the time its record states', () => {
    const line = '2026-12-21 05:04:00.100 UTC [197] ERROR: division by zero DETAIL: d HINT: h';
    expect(databaseLineTime(line)).toBe(Date.parse('2026-12-21T05:04:00.100Z'));
  });

  test('a JSON database line takes its ts, as text or as epoch seconds', () => {
    expect(databaseLineTime('{"ts":"2026-12-08T10:00:00Z","msg":"a"}')).toBe(Date.parse('2026-12-08T10:00:00Z'));
    expect(databaseLineTime('{"ts":1796724000.5,"msg":"a"}')).toBe(1796724000500);
    expect(databaseLineTime('{"ts":"yesterday"}')).toBeNull();
    expect(databaseLineTime('{not json')).toBeNull();
  });

  test('app times need a zone; bad values are no time', () => {
    expect(appLineTime('2026-12-08T10:00:00.5Z')).toBe(Date.parse('2026-12-08T10:00:00.5Z'));
    expect(appLineTime('2026-12-08T10:00:00')).toBeNull();
    expect(appLineTime('garbage')).toBeNull();
    expect(appLineTime(undefined)).toBeNull();
  });

  test('fractions longer than milliseconds read the same in every browser', () => {
    expect(appLineTime('2026-12-08T10:00:00.123456789Z')).toBe(Date.parse('2026-12-08T10:00:00.123Z'));
    expect(databaseLineTime('2026-12-08 10:00:00.123456789 UTC LOG')).toBe(Date.parse('2026-12-08T10:00:00.123Z'));
  });

  test('validTime refuses zero, negative, NaN and infinity', () => {
    expect([0, -5, Number.NaN, Infinity, null, undefined].map(validTime)).toEqual([null, null, null, null, null, null]);
    expect(validTime(5)).toBe(5);
  });
});

describe('merging', () => {
  test('orders timed lines oldest to newest and keeps equal times in arrival order', () => {
    let held = add(empty, 'fn:a', 'a', [{ timeMs: 20, text: 'late' }, { timeMs: 10, text: 'tie-first' }]);
    held = add(held, 'app:b', 'b', [{ timeMs: 10, text: 'tie-second' }]);
    expect(orderLines(held).timed.map((line) => line.text)).toEqual(['tie-first', 'tie-second', 'late']);
  });

  test('lines with a missing or bad time are kept apart, never given one', () => {
    const held = add(empty, 'database', 'Database', [{ timeMs: null, text: 'a' }, { timeMs: Number.NaN, text: 'b' }, { timeMs: 5, text: 'c' }]);
    const { timed, untimed } = orderLines(held);
    expect(timed.map((line) => line.text)).toEqual(['c']);
    expect(untimed.map((line) => line.text)).toEqual(['a', 'b']);
  });

  test('the same lines read again on follow are not added twice, new ones are', () => {
    const first = [{ timeMs: 1, text: 'x' }, { timeMs: 2, text: 'y' }];
    const once = add(empty, 'fn:a', 'a', first);
    const again = add(once, 'fn:a', 'a', [...first, { timeMs: 3, text: 'z' }]);
    expect(orderLines(again).timed.map((line) => line.text)).toEqual(['x', 'y', 'z']);
  });

  test('two equal lines in one answer stay two lines', () => {
    const held = add(empty, 'fn:a', 'a', [{ timeMs: 1, text: 'same' }, { timeMs: 1, text: 'same' }]);
    expect(held.size).toBe(2);
    expect(add(held, 'fn:a', 'a', [{ timeMs: 1, text: 'same' }, { timeMs: 1, text: 'same' }]).size).toBe(2);
  });

  test('the same text from two sources is two lines', () => {
    const held = add(add(empty, 'fn:a', 'a', [{ timeMs: 1, text: 'hi' }]), 'fn:b', 'b', [{ timeMs: 1, text: 'hi' }]);
    expect(held.size).toBe(2);
  });

  test('past the cap the oldest go first, the input is not changed, and the dropped keys are named', () => {
    const { held, dropped } = addLines(empty, 'fn:a', 'a', [{ timeMs: 1, text: 'old' }, { timeMs: 2, text: 'mid' }, { timeMs: 3, text: 'new' }], 2);
    expect(orderLines(held).timed.map((line) => line.text)).toEqual(['mid', 'new']);
    expect(dropped).toHaveLength(1);
    expect(empty.size).toBe(0);
  });

  test('timed and untimed lines are capped apart, each keeping its newest', () => {
    const { held, dropped } = addLines(empty, 'database', 'Database', [
      { timeMs: null, text: 'u1' }, { timeMs: null, text: 'u2' }, { timeMs: null, text: 'u3' }, { timeMs: 9, text: 't9' },
    ], 2);
    const { timed, untimed } = orderLines(held);
    expect(timed.map((line) => line.text)).toEqual(['t9']);
    expect(untimed.map((line) => line.text)).toEqual(['u2', 'u3']);
    expect(dropped).toHaveLength(1);
  });

  test('the same time and text from a second pod in a later answer is a new line', () => {
    const once = add(empty, 'app:web', 'Web', [{ timeMs: 1, text: 'ping', pod: 'web-1' }]);
    expect(add(once, 'app:web', 'Web', [{ timeMs: 1, text: 'ping', pod: 'web-2' }]).size).toBe(2);
  });

  test('the same time and text from two pods are two lines', () => {
    expect(add(empty, 'app:web', 'Web', [{ timeMs: 1, text: 'ping', pod: 'web-1' }, { timeMs: 1, text: 'ping', pod: 'web-2' }]).size).toBe(2);
  });
});

describe('text match', () => {
  test('ignores case and an empty term matches everything', () => {
    const line = { key: 'k', sourceId: 's', sourceName: 's', timeMs: 1, text: 'Boom Failed' };
    expect(matchesText(line, 'boom')).toBe(true);
    expect(matchesText(line, 'nope')).toBe(false);
    expect(matchesText(line, '')).toBe(true);
  });
});

describe('mergeLogText (EXC-1266)', () => {
  const at = (s: number, text: string) => `2026-12-24 09:00:${String(s).padStart(2, '0')}.000 UTC [1] LOG: ${text}`;
  const all = Date.parse('2026-12-24T08:00:00Z');

  test('adds what a poll brings on the newest end, once, whichever way the answer runs', () => {
    expect(mergeLogText(`${at(2, 'b')}\n${at(1, 'a')}\n`, `${at(3, 'c')}\n${at(2, 'b')}\n`, 10, all))
      .toBe(`${at(3, 'c')}\n${at(2, 'b')}\n${at(1, 'a')}\n`);
    expect(mergeLogText(`${at(1, 'a')}\n${at(2, 'b')}\n`, `${at(3, 'c')}\n${at(2, 'b')}\n`, 10, all))
      .toBe(`${at(1, 'a')}\n${at(2, 'b')}\n${at(3, 'c')}\n`);
  });

  test('keeps the newest lines asked for and drops those older than the range', () => {
    const held = `${at(2, 'b')}\n${at(1, 'a')}\n`;
    expect(mergeLogText(held, `${at(3, 'c')}\n`, 2, all)).toBe(`${at(3, 'c')}\n${at(2, 'b')}\n`);
    expect(mergeLogText(held, '', 10, Date.parse('2026-12-24T09:00:02Z'))).toBe(`${at(2, 'b')}\n`);
  });

  test('a line with no time stays beside the line it came with, and the newest time is found', () => {
    expect(mergeLogText(`${at(2, 'b')}\ncontinued\n${at(1, 'a')}\n`, `${at(3, 'c')}\n`, 10, all))
      .toBe(`${at(3, 'c')}\n${at(2, 'b')}\ncontinued\n${at(1, 'a')}\n`);
    expect(newestLogTime(`${at(2, 'b')}\nplain\n${at(5, 'e')}\n`)).toBe(Date.parse('2026-12-24T09:00:05Z'));
    expect(newestLogTime('plain\n')).toBeNull();
  });
});

describe('mergeLogText repeated and odd lines (EXC-1266)', () => {
  const at = (s: number, text: string) => `2026-12-24 09:00:${String(s).padStart(2, '0')}.000 UTC [1] LOG: ${text}`;
  const all = Date.parse('2026-12-24T08:00:00Z');

  test('a statement run again keeps every one of its continuation lines', () => {
    const held = `${at(0, 'started')}\n${at(1, 'statement: select *')}\n\tfrom t\n`;
    const again = `${at(5, 'statement: select *')}\n\tfrom t\n`;
    expect(mergeLogText(held, again, 10, all)).toBe(`${held}${again}`);
    expect(mergeLogText(held, held, 10, all)).toBe(held);
  });

  test('a line stating a time still to come does not move where the next poll asks from', () => {
    expect(newestLogTime(`${at(2, 'b')}\n2999-01-01 00:00:00 UTC continued\n`)).toBe(Date.parse('2026-12-24T09:00:02Z'));
  });
});

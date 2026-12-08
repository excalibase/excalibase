import { describe, test, expect } from 'vitest';
import { addLines, appLineTime, databaseLineTime, matchesText, orderLines, validTime, type LogLine } from './logMerge';

const empty = new Map<string, LogLine>();

describe('log times', () => {
  test('a database line has a time only when its own text states one with a zone', () => {
    expect(databaseLineTime('2026-12-08 10:00:00.250 UTC [1] LOG: ready')).toBe(Date.parse('2026-12-08T10:00:00.250Z'));
    expect(databaseLineTime('2026-12-08T10:00:00+07 LOG: x')).toBe(Date.parse('2026-12-08T10:00:00+07:00'));
    expect(databaseLineTime('2026-12-08 10:00:00 LOG: no zone')).toBeNull();
    expect(databaseLineTime('LOG: no time at all')).toBeNull();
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

  test('validTime refuses zero, negative, NaN and infinity', () => {
    expect([0, -5, Number.NaN, Infinity, null, undefined].map(validTime)).toEqual([null, null, null, null, null, null]);
    expect(validTime(5)).toBe(5);
  });
});

describe('merging', () => {
  test('orders timed lines oldest to newest and keeps equal times in arrival order', () => {
    let held = addLines(empty, 'fn:a', 'a', [{ timeMs: 20, text: 'late' }, { timeMs: 10, text: 'tie-first' }]);
    held = addLines(held, 'app:b', 'b', [{ timeMs: 10, text: 'tie-second' }]);
    expect(orderLines(held).timed.map((line) => line.text)).toEqual(['tie-first', 'tie-second', 'late']);
  });

  test('lines with a missing or bad time are kept apart, never given one', () => {
    const held = addLines(empty, 'database', 'Database', [{ timeMs: null, text: 'a' }, { timeMs: Number.NaN, text: 'b' }, { timeMs: 5, text: 'c' }]);
    const { timed, untimed } = orderLines(held);
    expect(timed.map((line) => line.text)).toEqual(['c']);
    expect(untimed.map((line) => line.text)).toEqual(['a', 'b']);
  });

  test('the same lines read again on follow are not added twice, new ones are', () => {
    const first = [{ timeMs: 1, text: 'x' }, { timeMs: 2, text: 'y' }];
    const once = addLines(empty, 'fn:a', 'a', first);
    const again = addLines(once, 'fn:a', 'a', [...first, { timeMs: 3, text: 'z' }]);
    expect(orderLines(again).timed.map((line) => line.text)).toEqual(['x', 'y', 'z']);
  });

  test('two equal lines in one answer stay two lines', () => {
    const held = addLines(empty, 'fn:a', 'a', [{ timeMs: 1, text: 'same' }, { timeMs: 1, text: 'same' }]);
    expect(held.size).toBe(2);
    expect(addLines(held, 'fn:a', 'a', [{ timeMs: 1, text: 'same' }, { timeMs: 1, text: 'same' }]).size).toBe(2);
  });

  test('the same text from two sources is two lines', () => {
    const held = addLines(addLines(empty, 'fn:a', 'a', [{ timeMs: 1, text: 'hi' }]), 'fn:b', 'b', [{ timeMs: 1, text: 'hi' }]);
    expect(held.size).toBe(2);
  });

  test('past the cap the oldest go first and the input is not changed', () => {
    const held = addLines(empty, 'fn:a', 'a', [{ timeMs: 1, text: 'old' }, { timeMs: 2, text: 'mid' }, { timeMs: 3, text: 'new' }], 2);
    expect(orderLines(held).timed.map((line) => line.text)).toEqual(['mid', 'new']);
    expect(empty.size).toBe(0);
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

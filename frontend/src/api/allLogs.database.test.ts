import { describe, test, expect, vi } from 'vitest';
import { api } from './client';
import { fetchDatabaseLines } from './allLogs';

// The lines as the server answers them: PostgreSQL's records unwrapped to plain text (EXC-1080).
describe('database lines', () => {
  test('an unwrapped record gets its time and level', async () => {
    const logs = [
      '2026-12-21 05:04:00.100 UTC [197] ERROR: division by zero',
      '2026-12-21 05:04:01.000 UTC [198] WARNING: role "a" has not been granted membership',
      '2026-12-21 05:04:02.000 UTC [199] LOG: checkpoint complete',
    ].join('\n');
    const get = vi.spyOn(api, 'get').mockResolvedValue({ data: { logs: `${logs}\n` } });

    const { lines } = await fetchDatabaseLines('p1', { label: '1h', lines: 100 }, '', new AbortController().signal);

    expect(lines.map((line) => line.level)).toEqual(['error', 'warn', undefined]);
    expect(lines.map((line) => line.timeMs)).toEqual(
      ['05:04:00.100', '05:04:01.000', '05:04:02.000'].map((time) => Date.parse(`2026-12-21T${time}Z`)),
    );
    get.mockRestore();
  });
});

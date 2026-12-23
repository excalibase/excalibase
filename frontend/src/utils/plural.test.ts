import { describe, expect, test } from 'vitest';
import { countOf } from './plural';

describe('countOf', () => {
  test('one is singular; none and several are plural', () => {
    expect(countOf(1, 'table')).toBe('1 table');
    expect(countOf(0, 'table')).toBe('0 tables');
    expect(countOf(2, 'table')).toBe('2 tables');
  });

  test('takes the plural where adding an s does not make it', () => {
    expect(countOf(2, 'copy', 'copies')).toBe('2 copies');
    expect(countOf(1, 'copy', 'copies')).toBe('1 copy');
  });
});

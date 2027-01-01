import { describe, test, expect } from 'vitest';
import { MYSQL_STAGE } from './stage';

const sources = import.meta.glob(['../**/*.{ts,tsx}', '!../**/*.test.{ts,tsx}'], { query: '?raw', import: 'default', eager: true }) as Record<string, string>;

// A mark with no stage reads "Beta".
const SAYS_BETA = /<BetaMark\s*\/>|['"]beta['"]|\(Beta\)|in beta/;

describe('the stage of MySQL', () => {
  test('is alpha, and no line about MySQL says beta or draws the mark without a stage', () => {
    expect(MYSQL_STAGE.stage).toBe('alpha');
    expect(Object.keys(sources).length).toBeGreaterThan(100);
    const saying = Object.entries(sources).flatMap(([file, text]) =>
      text.split('\n').filter((line) => /mysql/i.test(line) && SAYS_BETA.test(line)).map((line) => `${file}: ${line.trim()}`));
    expect(saying).toEqual([]);
  });
});

import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { expect, test } from 'vitest';
import { AXIS_TICK } from './chartTheme';

const root = resolve(__dirname, '..');
const V1_DASHBOARD = join('components', 'MonitoringDashboard.tsx');

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return sources(path);
    return /\.tsx$/.test(name) && !/\.test\./.test(name) ? [path] : [];
  });
}

test('axis ticks are painted with the readable text token', () => {
  expect(AXIS_TICK.fill).toBe('var(--text-secondary)');
});

test('every chart axis in the studio uses the shared tick style', () => {
  const bare: string[] = [];
  for (const file of sources(root)) {
    if (file.endsWith(V1_DASHBOARD)) continue;
    const text = readFileSync(file, 'utf8');
    for (const [index, match] of [...text.matchAll(/<[XY]Axis\b[\s\S]*?\/>/g)].entries()) {
      if (!match[0].includes('AXIS_TICK')) bare.push(`${file}#${index}`);
    }
  }
  expect(bare).toEqual([]);
});

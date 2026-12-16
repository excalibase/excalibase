import { describe, expect, test } from 'vitest';
import { INPUT_CLASS, COMPACT_INPUT_CLASS } from './inputStyles';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const config = readFileSync(resolve(__dirname, '../../../tailwind.config.js'), 'utf8');
const colors = [...config.matchAll(/^\s*'([a-z-]+)':\s/gm)].map((m) => m[1]);

describe('shared input style', () => {
  test.each([INPUT_CLASS, COMPACT_INPUT_CLASS])('uses a dark surface token that exists in the theme: %s', (cls) => {
    const surface = /\bbg-([a-z-]+)\b/.exec(cls)?.[1];
    expect(surface).toBeDefined();
    expect(colors).toContain(surface);
    expect(cls).toContain('border-border-secondary');
    expect(cls).toContain('text-text-primary');
  });
});

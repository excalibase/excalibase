import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, test } from 'vitest';

const css = readFileSync(resolve(__dirname, '../index.css'), 'utf8');

function block(selector: string): string {
  const start = css.indexOf(`${selector} {`);
  return css.slice(start, css.indexOf('}', start));
}

function token(scope: string, name: string): string {
  const match = new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6})`).exec(block(scope));
  if (!match) throw new Error(`--${name} not found in ${scope}`);
  return match[1];
}

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

const SURFACES = ['bg-primary', 'bg-secondary', 'bg-tertiary', 'surface-card', 'surface-hover'];

describe.each([[':root'], ['.dark']])('%s text tokens meet WCAG AA (4.5:1)', (scope) => {
  test.each(['text-secondary', 'text-tertiary'])('%s on every surface', (text) => {
    for (const surface of SURFACES) {
      const ratio = contrast(token(scope, text), token(scope, surface));
      expect(ratio, `${text} on ${surface}`).toBeGreaterThanOrEqual(4.5);
    }
  });
});

test('placeholders use the muted text token, not the browser default', () => {
  expect(css).toMatch(/::placeholder\s*{[^}]*var\(--text-tertiary\)/);
});

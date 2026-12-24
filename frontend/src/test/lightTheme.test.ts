import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, test, expect } from 'vitest';

const css = readFileSync(resolve(__dirname, '../index.css'), 'utf8');
const tailwind = readFileSync(resolve(__dirname, '../../tailwind.config.js'), 'utf8');

const block = (selector: string) => {
  const start = css.indexOf(`\n${selector} {`);
  return css.slice(start, css.indexOf('\n}', start));
};
const token = (selector: string, name: string) => new RegExp(`--${name}:\\s*(#[0-9a-f]{6})`, 'i').exec(block(selector))?.[1] ?? '';

function luminance(hex: string) {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
const contrast = (a: string, b: string) => {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
};

const DARK = {
  ok: { text: '#7ee2a8', surface: '#12211a', border: '#2f5a43' },
  warn: { text: '#f0c674', surface: '#2a1f12', border: '#5c4320' },
  bad: { text: '#ffb4b4', surface: '#241416', border: '#5c2a2a' },
};
describe.each(Object.entries(DARK))('the %s colour', (tone, dark) => {
  test('is the shared one, from the theme', () => {
    for (const part of ['text', 'surface', 'border']) expect(tailwind).toContain(`'${tone}-${part}': 'var(--${tone}-${part})'`);
  });

  test('keeps its dark values', () => {
    expect({ text: token('.dark', `${tone}-text`), surface: token('.dark', `${tone}-surface`), border: token('.dark', `${tone}-border`) }).toEqual(dark);
  });

  test('is readable on every light surface', () => {
    const text = token(':root', `${tone}-text`);
    const surfaces = [`${tone}-surface`, 'bg-primary', 'bg-secondary', 'bg-tertiary', 'surface-hover'];
    for (const surface of surfaces) expect(contrast(text, token(':root', surface)), surface).toBeGreaterThanOrEqual(4.5);
  });
});

describe('a dim layer', () => {
  test('is never pushed down by the spacing of the page it is written in', () => {
    expect(css).toMatch(/\.fixed\.inset-0\s*\{\s*margin:\s*0\s*!important;/);
  });
});

describe('the danger button', () => {
  test('takes the shared colour, so it follows the theme', () => {
    expect(css).toMatch(/\.dng \{ background: var\(--bad-surface\); border: 1px solid var\(--bad-border\); color: var\(--bad-text\);/);
  });
});

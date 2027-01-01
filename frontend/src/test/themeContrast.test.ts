import { readdirSync, readFileSync } from 'node:fs';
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

// The colours a link, a chosen tab or a mark is written in: a fixed colour of the theme, or one that follows the look.
const tailwind = readFileSync(resolve(__dirname, '../../tailwind.config.js'), 'utf8');

function linkColor(scope: string, name: string): string {
  const fixed = new RegExp(`${name.replace('purple-', '')}: '(#[0-9a-f]{6})'`, 'i').exec(tailwind);
  if (name.startsWith('purple-') && fixed) return fixed[1];
  const channels = new RegExp(`--${name}:\\s*(\\d+) (\\d+) (\\d+)`).exec(block(scope));
  if (!channels) throw new Error(`--${name} not found in ${scope}`);
  return toHex(channels.slice(1).map(Number));
}

const toHex = (rgb: number[]) => `#${rgb.map((c) => Math.round(c).toString(16).padStart(2, '0')).join('')}`;

// bg-purple-500/10 over a surface: the chosen row, the Beta mark.
function tinted(surface: string): string {
  const parts = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
  const under = parts(surface);
  return toHex(parts('#6946e6').map((c, i) => c * 0.1 + under[i] * 0.9));
}

describe.each([[':root'], ['.dark']])('%s link colours meet WCAG AA (4.5:1)', (scope) => {
  test.each(['purple-400', 'purple-300', 'accent-primary-hover'])('%s on every surface, plain and tinted', (link) => {
    const color = linkColor(scope, link);
    for (const surface of [...SURFACES, 'ok-surface', 'warn-surface', 'warn-header', 'bad-surface']) {
      const under = token(scope, surface);
      expect(contrast(color, under), `${link} on ${surface}`).toBeGreaterThanOrEqual(4.5);
      expect(contrast(color, tinted(under)), `${link} on tinted ${surface}`).toBeGreaterThanOrEqual(4.5);
    }
  });
});

test('the light look has no fixed dark surface under a link, a mark or a log line', () => {
  expect(contrast(linkColor(':root', 'purple-400'), tinted('#f4f0ff'))).toBeGreaterThanOrEqual(4.5);
  for (const file of ['services/v2/add/ChoiceList.tsx', 'onboarding/StepItem.tsx', 'containers/AppLogs.tsx']) {
    const source = readFileSync(resolve(__dirname, '../components', file), 'utf8');
    expect(source, file).not.toMatch(/(?<!dark:)bg-(\[#|black)/);
  }
});

// The link colours are purple-300, purple-400 and accent-primary-hover; the tests above measure them in both looks.
const UNMEASURED = /(?<![\w:-])text-(?:accent-primary(?!-hover)|(?!purple-[34]00)[a-z]+-\d{3}\b)/;

test('no link, and no chosen tab of a page, is written in a colour that is not measured', () => {
  const src = resolve(__dirname, '..');
  const files = readdirSync(src, { recursive: true, encoding: 'utf8' }).filter((f) => f.endsWith('.tsx') && !f.includes('.test.'));
  expect(files.length).toBeGreaterThan(100);
  const wrong = files.flatMap((file) => {
    const source = readFileSync(resolve(src, file), 'utf8');
    const tags = source.match(/<(?:a|Link|NavLink)\s(?:=>|[^>])*>/g) ?? [];
    // A class kept in a constant, and the underline of a chosen tab.
    const classes = (source.match(/'[^'\n]*'|"[^"\n]*"/g) ?? []).filter((c) => /\bunderline\b|\bborder-accent-primary\b/.test(c));
    return [...tags, ...classes].filter((part) => UNMEASURED.test(part)).map((part) => `${file}: ${UNMEASURED.exec(part)?.[0]}`);
  });
  expect(wrong).toEqual([]);
});

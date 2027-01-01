import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, test } from 'vitest';

const css = readFileSync(resolve(__dirname, '../index.css'), 'utf8');
const tailwind = readFileSync(resolve(__dirname, '../../tailwind.config.js'), 'utf8');

function block(selector: string): string {
  const start = css.indexOf(`${selector} {`);
  return css.slice(start, css.indexOf('\n}', start));
}

// The Design system board: every colour a page uses is one of these.
const DARK_TOKENS: Record<string, string> = {
  'bg-primary': '#0e1016',
  'bg-secondary': '#12151d',
  'surface-card': '#151821',
  'bg-tertiary': '#1a1e29',
  'surface-hover': '#1f1a33',
  'border-primary': '#252a36',
  'border-secondary': '#2c3242',
  'text-primary': '#e7e9ef',
  'text-secondary': '#c7ccd8',
  'text-tertiary': '#9aa1b2',
  'bg-input': '#0e1016',
};

describe('dark tokens match the Design system board', () => {
  test.each(Object.entries(DARK_TOKENS))('--%s is %s', (name, hex) => {
    expect(block('.dark')).toMatch(new RegExp(`--${name}:\\s*${hex}`, 'i'));
  });
});

describe('accent colours', () => {
  test('accent is #6946e6 and link/focus is #b9a4ff', () => {
    expect(tailwind).toMatch(/500: '#6946e6'/i);
    expect(tailwind).toMatch(/600: '#6946e6'/i);
    expect(tailwind).toContain("400: 'rgb(var(--purple-400) / <alpha-value>)'");
    expect(block('.dark')).toMatch(/--purple-400:\s*185 164 255;/);
    expect(block('.dark')).toMatch(/--purple-300:\s*201 185 255;/);
    expect(block('.dark')).toMatch(/--accent-primary-hover:\s*185 164 255;/);
  });
  test.each([
    ['ok-text', '#7ee2a8'], ['warn-text', '#f0c674'], ['bad-text', '#ffb4b4'], ['bad-surface', '#241416'], ['ok-border', '#2f5a43'],
  ])('dark semantic colour %s is %s', (name, hex) => {
    expect(tailwind).toContain(`'${name}': 'var(--${name})'`);
    expect(block('.dark')).toMatch(new RegExp(`--${name}:\\s*${hex}`, 'i'));
  });
});

describe('base controls', () => {
  test('the page declares a dark colour scheme', () => {
    expect(block('.dark')).toMatch(/color-scheme:\s*dark/);
  });
  test('keyboard focus is a 2px #b9a4ff outline on everything clickable', () => {
    expect(css).toMatch(/:focus-visible[^{]*{[^}]*outline:\s*2px solid #b9a4ff/i);
    expect(css).toMatch(/outline-offset:\s*2px/);
  });
  test('one disabled rule: 0.5 opacity and a not-allowed cursor', () => {
    expect(css).toMatch(/:disabled[^{]*{[^}]*opacity:\s*0\.5[^}]*cursor:\s*not-allowed/);
  });
  test('disabled inputs get a dashed border', () => {
    expect(css).toMatch(/input:disabled[^{]*{[^}]*border-style:\s*dashed/);
  });
  test('checkboxes and switches are drawn dark, not left to the browser', () => {
    expect(css).toMatch(/input\[type=checkbox\]\s*{[^}]*appearance:\s*none/);
    expect(css).toMatch(/input\[type=checkbox\]:checked\s*{[^}]*background:\s*#6946e6/i);
    expect(css).toMatch(/input\[type=checkbox\]\[role=switch\]/);
  });
  test('selects are dark', () => {
    expect(css).toMatch(/select\s*{[^}]*background-color:\s*var\(--bg-input\)/);
  });
  test('the control classes exist: btn, pri, ghost, dng, inp', () => {
    for (const name of ['btn', 'pri', 'ghost', 'dng', 'inp']) expect(css).toContain(`.${name} {`);
  });
});

/// <reference types="node" />
import { readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { beforeAll, describe, expect, test } from 'vitest';
import resolveConfig from 'tailwindcss/resolveConfig';

// Every text colour a page is written in has to be readable in both looks, on every surface and on every tint of its own
// kind that is in use. Classes are read, not the painted page: a colour put together while the page runs is not seen here.
const SRC = resolve(__dirname, '..');
const css = readFileSync(resolve(SRC, 'index.css'), 'utf8');
const files = readdirSync(SRC, { recursive: true, encoding: 'utf8' })
  .filter((file) => /\.tsx?$/.test(file) && !/\.test\.|^test\//.test(file))
  .map((file) => ({ file, source: readFileSync(resolve(SRC, file), 'utf8') }));
// One class list: a quoted string, or the part of a template between two expressions.
const classLists = files.flatMap(({ file, source }) =>
  (source.match(/'[^'\n]*'|"[^"\n]*"|`[^`]*`/g) ?? []).flatMap((text) => text.slice(1, -1).split(/\$\{|\}/)).map((list) => ({ file, classes: list.split(/\s+/) })));

const LOOKS = { light: ':root', dark: '.dark' } as const;
type Look = keyof typeof LOOKS;
type Rgb = readonly number[];
type Palette = Record<string, unknown>;

const SURFACES = ['bg-primary', 'bg-secondary', 'bg-tertiary', 'surface-card', 'surface-hover'];
// Colours that are shown together: amber text stands on an amber or a yellow tint.
const KINDS = [/red|error|bad/, /amber|yellow|orange|warn/, /green|emerald|ok-/, /blue|sky/, /purple|accent/];
const kindOf = (name: string) => KINDS.findIndex((kind) => kind.test(name));
// Labels of filled surfaces, whose own colour decides: a button, and the tooltip in the page's colours the other way round.
const NOT_MEASURED = new Set(['white', 'black', 'transparent', 'current', 'inherit', 'bg-primary']);

let textColors: Palette;
let backgrounds: Palette;
beforeAll(async () => {
  const config = await import(/* @vite-ignore */ pathToFileURL(resolve(SRC, '../tailwind.config.js')).href);
  const theme = resolveConfig(config.default).theme as unknown as { textColor: Palette; backgroundColor: Palette };
  textColors = theme.textColor;
  backgrounds = theme.backgroundColor;
});

function variable(look: Look, name: string): string {
  const read = (selector: string) => {
    const start = css.indexOf(`\n${selector} {`);
    return new RegExp(`--${name}:\\s*([^;]+);`).exec(css.slice(start, css.indexOf('\n}', start)))?.[1];
  };
  const value = read(LOOKS[look]) ?? read(':root');
  if (!value) throw new Error(`--${name} is not in index.css`);
  return value;
}

function rgb(look: Look, value: string): Rgb {
  const named = /var\(--([\w-]+)\)/.exec(value);
  const plain = named ? variable(look, named[1]) : value;
  if (plain.startsWith('#')) return [1, 3, 5].map((i) => parseInt(plain.slice(i, i + 2), 16));
  const channels = plain.match(/\d+/g);
  if (!channels || channels.length < 3) throw new Error(`no colour: ${value}`);
  return channels.slice(0, 3).map(Number);
}

// "red-400" in { red: { 400: … } }, "bad-text" in { 'bad-text': … }; undefined for a size such as "sm".
function lookup(palette: Palette, name: string): string | undefined {
  if (typeof palette[name] === 'string') return palette[name];
  const cut = name.lastIndexOf('-');
  const shade = cut > 0 ? (palette[name.slice(0, cut)] as Palette | undefined)?.[name.slice(cut + 1)] : undefined;
  return typeof shade === 'string' ? shade : undefined;
}

const over = (top: Rgb, alpha: number, under: Rgb): Rgb => top.map((c, i) => c * alpha + under[i] * (1 - alpha));

function contrast(a: Rgb, b: Rgb): number {
  const [hi, lo] = [a, b].map((color) => {
    const [r, g, bl] = color.map((c) => (c / 255 <= 0.03928 ? c / 255 / 12.92 : ((c / 255 + 0.055) / 1.055) ** 2.4));
    return 0.2126 * r + 0.7152 * g + 0.0722 * bl;
  }).sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

// The classes of one kind that a look shows: with a "dark:" partner in the list, the plain one is for the light look only.
function shown(look: Look, prefix: 'text' | 'bg', classes: readonly string[], palette: Palette): string[] {
  const found = classes.flatMap((name) => {
    const match = new RegExp(`^((?:[\\w-]+:)*)${prefix}-([a-z][\\w-]*(?:/\\d+)?)$`).exec(name);
    return match && lookup(palette, match[2].split('/')[0]) !== undefined ? [{ variants: match[1].replace('dark:', ''), dark: match[1].includes('dark:'), name: match[2] }] : [];
  });
  return found.filter((item) => (look === 'light' ? !item.dark
    : item.dark || !found.some((other) => other.dark && other.variants === item.variants))).map((item) => item.name);
}

function inUse(look: Look, prefix: 'text' | 'bg', palette: Palette): Map<string, string> {
  const names = new Map<string, string>();
  for (const { file, classes } of classLists) for (const name of shown(look, prefix, classes, palette)) if (!names.has(name)) names.set(name, file);
  return names;
}

describe.each(Object.keys(LOOKS) as Look[])('in the %s look', (look) => {
  test('every text colour in use is readable on every surface and on the tints of its kind', () => {
    const surfaces = SURFACES.map((name) => ({ name, color: rgb(look, `var(--${name})`) }));
    const tints = [...inUse(look, 'bg', backgrounds).keys()].filter((name) => name.includes('/') && kindOf(name) >= 0);
    expect(tints.length).toBeGreaterThan(8);
    const texts = [...inUse(look, 'text', textColors)].filter(([name]) => !NOT_MEASURED.has(name));
    expect(texts.length).toBeGreaterThan(12);
    // These colours carry no opacity of their own: text-red-400/70 would fall back to the colour around it.
    expect(texts.map(([name]) => name).filter((name) => name.includes('/'))).toEqual([]);
    const pale = texts.flatMap(([text, file]) => {
      const color = rgb(look, lookup(textColors, text.split('/')[0])!);
      const under = surfaces.flatMap((surface) => [surface, ...tints.filter((tint) => kindOf(tint) === kindOf(text)).map((tint) => {
        const [name, alpha] = tint.split('/');
        return { name: `${tint} on ${surface.name}`, color: over(rgb(look, lookup(backgrounds, name)!), Number(alpha) / 100, surface.color) };
      })]);
      const worst = under.map(({ name, color: below }) => ({ name, ratio: contrast(color, below) })).sort((a, b) => a.ratio - b.ratio)[0];
      return worst.ratio < 4.5 ? [`text-${text} on ${worst.name}: ${worst.ratio.toFixed(2)} (${file})`] : [];
    });
    expect(pale).toEqual([]);
  });

  test('a line of a chart stands out from its card', () => {
    const card = rgb(look, 'var(--surface-card)');
    const lines = files.flatMap(({ file, source }) => [...source.matchAll(/<(?:Line|polyline)\b[^>]*?\bstroke="([^"]+)"/g)].map(([, stroke]) => ({ file, stroke })));
    expect(lines.length).toBeGreaterThan(5);
    expect(lines.filter(({ stroke }) => contrast(rgb(look, stroke), card) < 3).map(({ file, stroke }) => `${stroke} (${file})`)).toEqual([]);
  });
});

test('no surface stays dark in the light look', () => {
  // A dim layer behind a dialog is meant to be dark; a pointer over a button only shades it.
  const wrong = classLists.filter(({ classes }) => !classes.includes('inset-0')).flatMap(({ file, classes }) =>
    classes.filter((name) => /^bg-(black(\/[1-9]\d)?|\[#[0-3].*\]|[a-z]+-9[05]0)$/.test(name)).map((name) => `${name} (${file})`));
  expect(wrong).toEqual([]);
});

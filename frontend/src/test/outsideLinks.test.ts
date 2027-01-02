import { describe, expect, test } from 'vitest';
import { DOCS_LINKS, DOCS_URL } from '../components/layout/v2/navV2';
import { sourceTexts } from './sourceTexts';

// Every address outside Studio that Studio opens (EXC-1637). Each was asked once and answered when it was written
// here. A new or changed address is asked first, then added. The test itself calls no network.
const ASKED_ONCE = [
  'https://console.cloud.google.com/apis/credentials',
  'https://excalibase.io/acceptable-use/',
  'https://excalibase.io/docs',
  'https://excalibase.io/docs/auth',
  'https://excalibase.io/docs/graphql',
  'https://excalibase.io/docs/rest',
  'https://excalibase.io/privacy/',
  'https://excalibase.io/terms/',
  'https://github.com/excalibase/excalibase/blob/main/docs/cloudflare-tunnel.md',
  'https://github.com/settings/developers',
];

// Shown as text only, never opened: the base of our API in code to copy, the form of a sheet's address, a sample site.
const SHOWN_ONLY = ['https://app.excalibase.io/api', 'https://docs.google.com/spreadsheets/d/...', 'https://web.excalibase.app'];

// Made-up names that lead nowhere on purpose: example names, .test, localhost; and the name of the SVG format.
const MADE_UP = /^https?:\/\/([^/]*\.)?(example\.[a-z]+|[^/]*\.test|[^/]*localhost|www\.w3\.org)(?=[/:]|$)/;

const sources = () => sourceTexts().map(({ text }) => text.replaceAll('${DOCS_URL}', DOCS_URL));

function addresses(text: string): string[] {
  return [...text.matchAll(/https?:\/\/[a-z0-9-]+(?:\.[a-z0-9-]+)+[\w./#?=%&:-]*/gi)]
    .map((m) => (m[0].endsWith('...') ? m[0] : m[0].replace(/\.$/, '')))
    .filter((a) => !MADE_UP.test(a) && a !== `${DOCS_URL}/`);
}

describe('addresses outside Studio (EXC-1637)', () => {
  test('Studio uses only the addresses of these two lists', () => {
    expect([...new Set(sources().flatMap(addresses))].sort()).toEqual([...ASKED_ONCE, ...SHOWN_ONLY].sort());
  });
  test('the search offers only pages of the documentation from that list', () => {
    for (const link of DOCS_LINKS) expect(ASKED_ONCE).toContain(link.to);
  });
  test('an address is found in a string, in a template and in a sentence, and made-up names are left out', () => {
    expect(addresses("a: 'https://excalibase.io/docs/x', see https://a.b.io/c. or `https://api.example.com/q` http://x.localhost"))
      .toEqual(['https://excalibase.io/docs/x', 'https://a.b.io/c']);
  });
});

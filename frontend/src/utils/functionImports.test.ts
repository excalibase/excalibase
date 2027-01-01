import { describe, expect, test } from 'vitest';
import { importsToAllow, remoteImports } from './functionImports';

const file = (content: string) => ({ path: 'index.ts', content });
const egress = (effectiveHosts: string[], builtInImports?: string[]) => ({ allowedHosts: [], defaultHosts: [], effectiveHosts, builtInImports });

describe('functionImports', () => {
  test('finds what the runtime would fetch in every file, each once', () => {
    expect(remoteImports([
      file('import a from "npm:a@1";\nexport { b } from \'jsr:@std/path@1\';\nconst c = await import("https://esm.sh/preact@10");\nimport "./local.ts";\nimport { readFile } from "node:fs";'),
      file('import a from "npm:a@1";\nimport "npm:side@1";'),
    ])).toEqual(['npm:a@1', 'jsr:@std/path@1', 'https://esm.sh/preact@10', 'npm:side@1']);
  });

  test('leaves out what never reaches the runtime: comments and imports of types', () => {
    expect(remoteImports([file('// import a from "npm:a@1";\nimport type { B } from "npm:b@1";\nimport type C from "npm:c@1";\nimport d from "npm:d@1";')])).toEqual(['npm:d@1']);
  });

  test('a host is reached by its own entry or a wildcard above it, on the port of https only', () => {
    const imports = ['npm:a@1', 'jsr:@std/path@1', 'https://cdn.esm.sh/x', 'https://esm.sh/y'];
    const hosts = (entries: string[]) => importsToAllow(imports, egress(entries, [])).map((b) => b.host);
    expect(hosts([])).toEqual(['registry.npmjs.org', 'jsr.io', 'cdn.esm.sh', 'esm.sh']);
    expect(hosts(['registry.npmjs.org:443', 'jsr.io:8443', '*.esm.sh:443'])).toEqual(['jsr.io', 'esm.sh']);
  });

  test('says nothing of what is built in, or while the server has not said that it checks', () => {
    expect(importsToAllow(['npm:zod@^3.22.0'], egress([], ['npm:zod@^3.22.0']))).toEqual([]);
    expect(importsToAllow(['npm:a@1'], egress([]))).toEqual([]);
    expect(importsToAllow(['npm:a@1'], undefined)).toEqual([]);
  });
});

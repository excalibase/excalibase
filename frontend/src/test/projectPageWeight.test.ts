// @vitest-environment node
// EXC-1407: what the project page downloads before it can draw. Counted in modules, not in
// milliseconds: a static import below a page is fetched with the page, a lazy import() is not.
import { existsSync, readFileSync, statSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import ts from 'typescript';
import { describe, expect, test } from 'vitest';

const SRC = resolve(__dirname, '..');

const staticSpecifiers = (file: string): string[] => {
  const source = ts.createSourceFile(file, readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, false);
  return source.statements.flatMap((statement) => {
    if (ts.isImportDeclaration(statement)) {
      const clause = statement.importClause;
      const named = clause?.namedBindings;
      const onlyTypes = clause !== undefined
        && (clause.isTypeOnly || (!clause.name && !!named && ts.isNamedImports(named) && named.elements.every((e) => e.isTypeOnly)));
      return onlyTypes ? [] : [(statement.moduleSpecifier as ts.StringLiteral).text];
    }
    if (ts.isExportDeclaration(statement) && statement.moduleSpecifier && !statement.isTypeOnly) {
      return [(statement.moduleSpecifier as ts.StringLiteral).text];
    }
    return [];
  });
};

const sourceFile = (from: string, specifier: string): string | undefined => {
  const base = resolve(dirname(from), specifier);
  return [base, `${base}.ts`, `${base}.tsx`, `${base}/index.ts`, `${base}/index.tsx`]
    .find((path) => existsSync(path) && statSync(path).isFile());
};

// Every package and source file reached from the entry by static imports.
const loadedWith = (entry: string): Set<string> => {
  const reached = new Set<string>();
  const queue = [resolve(SRC, entry)];
  for (let file = queue.pop(); file; file = queue.pop()) {
    if (reached.has(file)) continue;
    reached.add(file);
    if (!/\.tsx?$/.test(file)) continue;
    for (const specifier of staticSpecifiers(file)) {
      if (!specifier.startsWith('.')) {
        reached.add(specifier);
        continue;
      }
      const next = sourceFile(file, specifier);
      if (!next) throw new Error(`${file} imports ${specifier}, which was not found`);
      queue.push(next);
    }
  }
  return reached;
};

const HEAVY = /^(recharts|@codemirror\/|@lezer\/|@xyflow\/|@mongodb-js\/|mongodb)/;
const heavyIn = (entry: string) => [...loadedWith(entry)].filter((name) => HEAVY.test(name)).sort();

describe('what the project page loads before it draws', () => {
  test('the walk sees a heavy package where there is one', () => {
    expect(heavyIn('components/sql/v2/SqlEditorV2.tsx').length).toBeGreaterThan(0);
  });

  test('the service cards come without the editor or the charts', () => {
    expect(heavyIn('pages/ProjectServicesPage.tsx')).toEqual([]);
  });

  test('the database panel opens on its overview without the editor or the charts', () => {
    expect(heavyIn('components/services/v2/DatabasePanel.tsx')).toEqual([]);
  });

  // The database panel comes with the page on purpose: fetched on the click it took 0.4 s to open.
  test('the other panels are fetched only when their service is opened', () => {
    const page = loadedWith('pages/ProjectServicesPage.tsx');
    const panels = ['AppPanel', 'SitePanel', 'StoragePanel', 'FunctionsPanel'];
    expect(panels.filter((name) => page.has(resolve(SRC, `components/services/v2/${name}.tsx`)))).toEqual([]);
  });
});

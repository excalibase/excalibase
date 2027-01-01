import type { EdgeFile, EdgeFunction } from '../../../types/edgefn';
import SCHEDULE_EXAMPLE from './scheduleExample.txt?raw';

export const INDEX = 'index.ts';

export const DEFAULT_INDEX_TS = `export default async (req: Request): Promise<Response> => {
  const { name = 'world' } = await req.json().catch(() => ({}));
  return Response.json({ message: \`Hello \${name}\` });
};
`;

// The example lives in a file of its own, so the bundler's and the runtime's tests run the very text Studio offers.
export const scheduleExample = (id: string): string => SCHEDULE_EXAMPLE.replaceAll('__FUNCTION_ID__', () => id.trim());

export const isUntouched = (draft: Draft): boolean => draft.files.length === 1 && draft.files[0].content === DEFAULT_INDEX_TS;

export const withScheduleExample = (draft: Draft): Draft => setContent(draft, 0, scheduleExample(draft.id));

// The example's job calls this very function, so its name follows the ID, also after an edit; other code is left alone.
const EXAMPLE_MARK = '// When to run, in UTC.';
const ownJob = (id: string): string => `moduleName: "${id.trim()}"`;
export const withId = (draft: Draft, id: string): Draft => ({
  ...draft, id,
  files: draft.files.map((f) => (f.content.includes(EXAMPLE_MARK) ? { ...f, content: f.content.replace(ownJob(draft.id), () => ownJob(id)) } : f)),
});

export interface Draft {
  readonly id: string;
  readonly name: string;
  readonly files: readonly EdgeFile[];
}

export const blankDraft = (): Draft => ({ id: '', name: '', files: [{ path: INDEX, content: DEFAULT_INDEX_TS }] });

// A record that cannot be read has no code to show: the form starts with an empty index.ts.
export const draftOf = (fn: EdgeFunction): Draft => ({
  id: fn.id,
  name: fn.name,
  files: fn.broken ? [{ path: INDEX, content: '' }] : fn.files.map((f) => ({ ...f })),
});

// Why this draft cannot be deployed, in plain words; null when it can. The server needs an id, a name and an
// index.ts; two files with one path would overwrite each other.
export function deployProblem(draft: Draft): string | null {
  const paths = draft.files.map((f) => f.path.trim());
  if (draft.id.trim() === '') return 'Give the function an ID.';
  if (draft.name.trim() === '') return 'Give it a display name.';
  if (!paths.includes(INDEX)) return 'A function needs an index.ts file.';
  if (paths.some((p) => p === '')) return 'Every file needs a name.';
  if (new Set(paths).size !== paths.length) return 'Two files have the same name; each file needs its own.';
  return null;
}

export const canDeploy = (draft: Draft): boolean => deployProblem(draft) === null;

const replaceAt = (draft: Draft, index: number, change: Partial<EdgeFile>): Draft => ({
  ...draft,
  files: draft.files.map((f, i) => (i === index ? { ...f, ...change } : f)),
});

export const setContent = (draft: Draft, index: number, content: string): Draft => replaceAt(draft, index, { content });

// The first file called index.ts is the entry point and stays; another file typed to that name is a duplicate to fix.
export const isEntry = (draft: Draft, index: number): boolean => draft.files.findIndex((f) => f.path === INDEX) === index;

export function renameFile(draft: Draft, index: number, path: string): Draft {
  return isEntry(draft, index) ? draft : replaceAt(draft, index, { path });
}

export function addFile(draft: Draft): Draft {
  const taken = new Set(draft.files.map((f) => f.path));
  let n = draft.files.length;
  while (taken.has(`helper-${n}.ts`)) n += 1;
  return { ...draft, files: [...draft.files, { path: `helper-${n}.ts`, content: '// helper module\n' }] };
}

export function removeFile(draft: Draft, index: number): Draft {
  if (isEntry(draft, index)) return draft;
  return { ...draft, files: draft.files.filter((_, i) => i !== index) };
}

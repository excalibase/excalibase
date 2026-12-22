import { describe, expect, test } from 'vitest';
import { addFile, blankDraft, canDeploy, deployProblem, draftOf, removeFile, renameFile, setContent, DEFAULT_INDEX_TS, INDEX } from './functionDraft';

describe('function draft', () => {
  test('a blank draft has the starter index.ts and cannot be deployed without an id and a name', () => {
    const draft = blankDraft();
    expect(draft.files).toEqual([{ path: INDEX, content: DEFAULT_INDEX_TS }]);
    expect(canDeploy(draft)).toBe(false);
    expect(canDeploy({ ...draft, id: 'hello', name: 'Hello' })).toBe(true);
  });

  test('a draft needs an index.ts', () => {
    expect(canDeploy({ id: 'a', name: 'A', files: [{ path: 'main.ts', content: '' }] })).toBe(false);
  });

  test('two files with one path cannot be deployed', () => {
    const draft = { id: 'a', name: 'A', files: [{ path: INDEX, content: '' }, { path: 'x.ts', content: '' }, { path: 'x.ts', content: '' }] };
    expect(canDeploy(draft)).toBe(false);
  });

  test('an empty path cannot be deployed', () => {
    expect(canDeploy({ id: 'a', name: 'A', files: [{ path: INDEX, content: '' }, { path: '  ', content: '' }] })).toBe(false);
  });

  test('every edit returns a new draft and leaves the old one alone', () => {
    const start = { ...blankDraft(), id: 'a', name: 'A' };
    const added = addFile(start);
    expect(added.files.map((f) => f.path)).toEqual([INDEX, 'helper-1.ts']);
    expect(start.files).toHaveLength(1);
    const edited = setContent(added, 1, 'export const x = 1;');
    expect(edited.files[1].content).toBe('export const x = 1;');
    expect(added.files[1].content).not.toBe('export const x = 1;');
    expect(renameFile(edited, 1, 'util.ts').files[1].path).toBe('util.ts');
  });

  test('a new file never takes the name of one that exists', () => {
    const start = { ...blankDraft(), files: [{ path: INDEX, content: '' }, { path: 'helper-1.ts', content: '' }] };
    expect(addFile(start).files.map((f) => f.path)).toEqual([INDEX, 'helper-1.ts', 'helper-2.ts']);
  });

  test('index.ts cannot be removed or renamed; other files can', () => {
    const draft = addFile(blankDraft());
    expect(removeFile(draft, 0)).toBe(draft);
    expect(renameFile(draft, 0, 'main.ts')).toBe(draft);
    expect(removeFile(draft, 1).files.map((f) => f.path)).toEqual([INDEX]);
  });

  test('a second file typed to the name index.ts is a duplicate that can still be renamed or removed', () => {
    const draft = { ...blankDraft(), files: [{ path: INDEX, content: 'a' }, { path: INDEX, content: 'b' }] };
    expect(renameFile(draft, 1, 'util.ts').files[1].path).toBe('util.ts');
    expect(removeFile(draft, 1).files).toHaveLength(1);
    expect(renameFile(draft, 0, 'x.ts')).toBe(draft);
  });

  test('an existing function opens as a draft of its own files', () => {
    const fn = { id: 'hello', projectId: 'p1', name: 'Hello', description: 'x', files: [{ path: INDEX, content: 'a' }, { path: 'u.ts', content: 'b' }], active: true, version: 3, createdAt: '', updatedAt: '' };
    const draft = draftOf(fn);
    expect(draft).toEqual({ id: 'hello', name: 'Hello', files: fn.files });
    expect(draft.files).not.toBe(fn.files);
  });
});

describe('deployProblem', () => {
  const ok = { id: 'a', name: 'A', files: [{ path: INDEX, content: '' }] };
  test.each([
    ['no id', { ...ok, id: ' ' }, 'Give the function an ID.'],
    ['no display name', { ...ok, name: '' }, 'Give it a display name.'],
    ['no index.ts', { ...ok, files: [{ path: 'main.ts', content: '' }] }, 'A function needs an index.ts file.'],
    ['an unnamed file', { ...ok, files: [...ok.files, { path: '  ', content: '' }] }, 'Every file needs a name.'],
    ['two files with one name', { ...ok, files: [...ok.files, { path: 'b.ts', content: '' }, { path: 'b.ts', content: '' }] }, 'Two files have the same name; each file needs its own.'],
  ])('%s says why', (_label, draft, reason) => {
    expect(deployProblem(draft)).toBe(reason);
    expect(canDeploy(draft)).toBe(false);
  });
  test('a good draft has no problem', () => {
    expect(deployProblem(ok)).toBeNull();
    expect(canDeploy(ok)).toBe(true);
  });
});

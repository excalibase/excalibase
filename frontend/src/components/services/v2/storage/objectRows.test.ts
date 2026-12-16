import { describe, expect, test } from 'vitest';
import type { StorageObject } from '../../../../hooks/useStorage';
import { crumbs, listAt } from './objectRows';

const obj = (key: string, size = 10): StorageObject => ({ id: key, bucketId: 'b', key, size, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' });
const ALL = [obj('logo.png'), obj('docs/a.pdf'), obj('docs/b.pdf'), obj('docs/img/c.png'), obj('avatars/u1.jpg')];

describe('listAt', () => {
  test('the top level shows each folder once, then the files', () => {
    const view = listAt(ALL, '', '');
    expect(view.folders).toEqual([{ name: 'avatars/', prefix: 'avatars/' }, { name: 'docs/', prefix: 'docs/' }]);
    expect(view.files.map((f) => f.name)).toEqual(['logo.png']);
  });

  test('inside a folder, names are shown relative to it and sub-folders appear', () => {
    const view = listAt(ALL, 'docs/', '');
    expect(view.folders).toEqual([{ name: 'img/', prefix: 'docs/img/' }]);
    expect(view.files.map((f) => [f.name, f.key])).toEqual([['a.pdf', 'docs/a.pdf'], ['b.pdf', 'docs/b.pdf']]);
  });

  test('the filter narrows names, not keys of other folders', () => {
    expect(listAt(ALL, 'docs/', 'b.').files.map((f) => f.key)).toEqual(['docs/b.pdf']);
    expect(listAt(ALL, '', 'DOCS').folders.map((f) => f.name)).toEqual(['docs/']);
  });

  test('a file keeps its size and modified time', () => {
    const [file] = listAt([obj('x.txt', 2048)], '', '').files;
    expect(file).toMatchObject({ key: 'x.txt', size: 2048, modified: '2026-10-02T00:00:00Z' });
  });
});

describe('crumbs', () => {
  test('each level links to its own prefix', () => {
    expect(crumbs('avatars', 'a/b/')).toEqual([{ label: 'avatars', prefix: '' }, { label: 'a', prefix: 'a/' }, { label: 'b', prefix: 'a/b/' }]);
    expect(crumbs('avatars', '')).toEqual([{ label: 'avatars', prefix: '' }]);
  });
});

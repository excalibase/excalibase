import { describe, test, expect } from 'vitest';
import { EditorState } from '@codemirror/state';
import { EditorView } from '@codemirror/view';
import { selectedOrWhole } from './editorSelection';

const editorWith = (doc: string, anchor = 0, head = 0) => new EditorView({ state: EditorState.create({ doc, selection: { anchor, head } }) });

describe('selectedOrWhole', () => {
  test('the selected text when there is a selection', () => {
    expect(selectedOrWhole(editorWith('SELECT 1; UPDATE t SET a = 1', 10, 28))).toBe('UPDATE t SET a = 1');
  });

  test('the whole editor when nothing is selected', () => {
    expect(selectedOrWhole(editorWith('UPDATE t SET a = 1'))).toBe('UPDATE t SET a = 1');
  });

  test('nothing before the editor exists', () => {
    expect(selectedOrWhole(null)).toBe('');
  });
});

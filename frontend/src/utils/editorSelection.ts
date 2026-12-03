import type { EditorView } from '@codemirror/view';

// The selected text, or the whole editor when nothing is selected.
export function selectedOrWhole(editor: EditorView | null): string {
  if (!editor) return '';
  const { from, to } = editor.state.selection.main;
  return from < to ? editor.state.sliceDoc(from, to) : editor.state.doc.toString();
}

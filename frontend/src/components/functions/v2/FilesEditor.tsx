import { X } from 'lucide-react';
import { addFile, isEntry, removeFile, renameFile, setContent, type Draft } from './functionDraft';

interface Props {
  readonly draft: Draft;
  readonly active: number;
  readonly onActive: (index: number) => void;
  readonly onChange: (draft: Draft) => void;
}

// The function's files: one tab each, index.ts fixed, the others renamed or removed. The editor shows the active file.
export function FilesEditor({ draft, active, onActive, onChange }: Props) {
  const file = draft.files[active] ?? draft.files[0];
  const index = draft.files.indexOf(file);
  const remove = (at: number) => {
    onChange(removeFile(draft, at));
    onActive(Math.max(0, at - 1));
  };
  const add = () => {
    onChange(addFile(draft));
    onActive(draft.files.length);
  };
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-xs text-text-tertiary">Files</span>
        <button type="button" className="ghost" onClick={add}>Add file</button>
      </div>
      <div role="tablist" aria-label="Files" className="flex flex-wrap gap-1">
        {draft.files.map((f, i) => (
          <span key={`${f.path}-${i}`} className={`flex items-center gap-1 rounded-lg border px-2 py-1 font-mono text-xs ${i === index ? 'border-accent-primary text-text-primary' : 'border-border-primary text-text-secondary'}`}>
            <button type="button" role="tab" aria-selected={i === index} onClick={() => onActive(i)}>{f.path || '(no name)'}</button>
            {!isEntry(draft, i) && (
              <button type="button" aria-label={`Remove ${f.path || 'file'}`} className="text-text-tertiary hover:text-bad-text" onClick={() => remove(i)}>
                <X className="h-3 w-3" aria-hidden="true" />
              </button>
            )}
          </span>
        ))}
      </div>
      {!isEntry(draft, index) && (
        <input aria-label="File name" className="inp w-full font-mono text-xs" value={file.path} onChange={(e) => onChange(renameFile(draft, index, e.target.value))} />
      )}
      <textarea
        aria-label="File content" rows={14} spellCheck={false} value={file.content}
        onChange={(e) => onChange(setContent(draft, index, e.target.value))}
        className="inp w-full py-2 font-mono text-xs" data-testid="fn-code-input"
      />
    </div>
  );
}

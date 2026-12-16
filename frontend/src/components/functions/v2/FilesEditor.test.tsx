import { describe, expect, test, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useState } from 'react';
import { FilesEditor } from './FilesEditor';
import { blankDraft, type Draft } from './functionDraft';

function Harness({ start = blankDraft(), spy }: { readonly start?: Draft; readonly spy?: (draft: Draft) => void }) {
  const [draft, setDraft] = useState(start);
  const [active, setActive] = useState(0);
  return <FilesEditor draft={draft} active={active} onActive={setActive} onChange={(next) => { spy?.(next); setDraft(next); }} />;
}

describe('FilesEditor', () => {
  test('typing in the editor changes only the active file and never mutates the draft it was given', () => {
    const start = blankDraft();
    const spy = vi.fn();
    render(<Harness start={start} spy={spy} />);
    fireEvent.change(screen.getByLabelText('File content'), { target: { value: 'export default 1' } });
    expect(spy.mock.calls.at(-1)?.[0].files[0].content).toBe('export default 1');
    expect(start.files[0].content).not.toBe('export default 1');
  });

  test('a new file opens selected; removing it goes back to the one before', async () => {
    render(<Harness />);
    await userEvent.click(screen.getByRole('button', { name: 'Add file' }));
    expect(screen.getByRole('tab', { name: 'helper-1.ts', selected: true })).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Remove helper-1.ts' }));
    expect(screen.getByRole('tab', { name: 'index.ts', selected: true })).toBeInTheDocument();
  });

  test('index.ts has no name field and no remove button', () => {
    render(<Harness />);
    expect(screen.queryByLabelText('File name')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Remove/ })).not.toBeInTheDocument();
  });
});

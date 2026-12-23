import { describe, test, expect } from 'vitest';
import { useState } from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { VisualJsonEditor, type Parsed } from './VisualJsonEditor';

const parse = (text: string): Parsed<number> =>
  /^\d+$/.test(text) ? { ok: true, value: Number(text) } : { ok: false, error: 'not a number' };

function Harness({ start }: Readonly<{ start: string }>) {
  const [text, setText] = useState(start);
  return (
    <VisualJsonEditor label="Value" text={text} onTextChange={setText} parse={parse}
      renderVisual={(value, onChange) => <button type="button" onClick={() => onChange(value + 1)}>is {value}</button>} />
  );
}

describe('VisualJsonEditor', () => {
  test('a change on the Visual tab rewrites the text', async () => {
    const u = userEvent.setup();
    render(<Harness start="1" />);
    await u.click(screen.getByRole('button', { name: 'is 1' }));
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(screen.getByRole('textbox', { name: 'Value' })).toHaveValue('2');
  });

  test('text the Visual tab cannot show opens on JSON, and says why until it is edited', async () => {
    const u = userEvent.setup();
    render(<Harness start="x" />);
    expect(screen.getByRole('textbox', { name: 'Value' })).toHaveValue('x');
    await u.click(screen.getByRole('tab', { name: 'Visual' }));
    expect(screen.getByRole('alert')).toHaveTextContent('not a number');
    await u.type(screen.getByRole('textbox', { name: 'Value' }), '{Backspace}7');
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });
});

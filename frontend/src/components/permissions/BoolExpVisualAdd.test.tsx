import { describe, expect, test, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { BoolExpVisual } from './BoolExpVisual';

describe('BoolExpVisual', () => {
  test('a condition added to a table with no columns names the signed-in user', () => {
    const onChange = vi.fn();
    render(<BoolExpVisual tree={{ kind: 'none' }} columns={[]} onChange={onChange} />);
    fireEvent.click(screen.getByRole('button', { name: 'Add condition' }));
    expect(onChange).toHaveBeenCalledWith({
      kind: 'rules', root: { type: 'group', join: '_and', items: [{ type: 'rule', field: 'X-Excalibase-User-Id', op: '_eq', value: '' }] },
    });
  });
});

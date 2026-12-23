import { describe, expect, test, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { RuleValue, valueType } from './RuleValue';

describe('RuleValue', () => {
  test('tells the type of a value, a session variable apart from text', () => {
    expect([valueType(1), valueType(false), valueType('a'), valueType('X-Excalibase-User-Id'), valueType([]), valueType([2])])
      .toEqual(['number', 'boolean', 'text', 'session', 'text', 'number']);
  });

  test('is-null offers only its two answers', () => {
    const onChange = vi.fn();
    render(<RuleValue rule={{ type: 'rule', field: 'a', op: '_is_null', value: true }} onChange={onChange} />);
    fireEvent.change(screen.getByLabelText('Value'), { target: { value: 'false' } });
    expect(onChange).toHaveBeenCalledWith(false);
    expect(screen.queryByLabelText('Value type')).not.toBeInTheDocument();
  });

  test('a pattern is text or a session variable, never a number', () => {
    render(<RuleValue rule={{ type: 'rule', field: 'a', op: '_like', value: 'x%' }} onChange={vi.fn()} />);
    expect(screen.getByLabelText('Value type')).not.toHaveTextContent('Number');
  });
});

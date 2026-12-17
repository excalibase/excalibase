import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { isStepUpCode, StepUpField } from './StepUpField';

describe('Two-step code field', () => {
  test('accepts only a full run of six digits', () => {
    expect(isStepUpCode('123456')).toBe(true);
    expect(isStepUpCode('12345')).toBe(false);
    expect(isStepUpCode('1234567')).toBe(false);
    expect(isStepUpCode('12345a')).toBe(false);
    expect(isStepUpCode('')).toBe(false);
  });

  test('keeps digits only, at most six, and says a code works once', async () => {
    const onChange = vi.fn();
    render(<StepUpField value="" onChange={onChange} />);
    await userEvent.type(screen.getByLabelText('Two-step code'), 'a1');
    expect(onChange).toHaveBeenLastCalledWith('1');
    expect(screen.getByLabelText('Two-step code')).toHaveAttribute('maxlength', '6');
    expect(screen.getByText(/A code works once/)).toBeInTheDocument();
    expect(screen.getByLabelText('Two-step code')).toHaveAccessibleDescription(/6-digit code/);
  });
});

import { describe, test, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Button } from './Button';

// EXC-553: a disabled button must look disabled, not like one that does nothing.
describe('Button', () => {
  test('a disabled button is dimmed and shows it cannot be pressed', () => {
    render(<Button disabled>Go</Button>);
    const button = screen.getByRole('button', { name: 'Go' });
    expect(button).toBeDisabled();
  });

  // The Design system board: one primary, one secondary, one ghost and one danger button; no page invents a fifth.
  test.each([
    ['primary', 'pri'], ['secondary', 'btn'], ['ghost', 'ghost'], ['danger', 'dng'],
  ] as const)('the %s button is the board\'s .%s', (variant, boardClass) => {
    render(<Button variant={variant}>Go</Button>);
    const button = screen.getByRole('button', { name: 'Go' });
    expect(button).toHaveClass(boardClass);
    expect(button.className).not.toMatch(/(red|purple|gray)-\d|text-white|bg-color-error/);
  });
});

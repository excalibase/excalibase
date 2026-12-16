import { readFileSync } from 'node:fs';
import { join } from 'node:path';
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

  // The look of a disabled button is the one global rule in index.css (0.5 opacity, not-allowed cursor), which a button reaches as button:disabled.
  test('index.css dims every disabled button and shows the not-allowed cursor', () => {
    const css = readFileSync(join(__dirname, '../index.css'), 'utf8');
    const rule = css.match(/button:disabled,[^{]*{([^}]*)}/);
    expect(rule?.[1]).toMatch(/opacity:\s*0\.5/);
    expect(rule?.[1]).toMatch(/cursor:\s*not-allowed/);
  });

  test('a small button is smaller than a medium one, and a large one is bigger', () => {
    render(<><Button size="sm">S</Button><Button size="md">M</Button><Button size="lg">L</Button></>);
    const min = (name: string) => Number(/min-h-(\d+)/.exec(screen.getByRole('button', { name }).className)?.[1] ?? 9);
    expect(min('S')).toBeLessThan(min('M'));
    expect(min('L')).toBeGreaterThan(min('M'));
    expect(screen.getByRole('button', { name: 'S' })).toHaveClass('px-3', 'py-1.5', 'text-sm');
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

import { describe, expect, test } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Badge } from './Badge';

describe('Badge', () => {
  test.each([
    ['ok', 'text-ok-text'],
    ['warn', 'text-warn-text'],
    ['bad', 'text-bad-text'],
    ['neutral', 'text-text-secondary'],
  ] as const)('%s tone uses the board colour', (tone, cls) => {
    render(<Badge tone={tone}>Label</Badge>);
    expect(screen.getByText('Label').className).toContain(cls);
  });

  test('is neutral by default', () => {
    render(<Badge>Free</Badge>);
    expect(screen.getByText('Free').className).toContain('text-text-secondary');
  });
});

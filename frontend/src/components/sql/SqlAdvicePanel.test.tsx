import { afterEach, describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { SqlAdvicePanel } from './SqlAdvicePanel';
import type { SqlFinding } from '../../types/schema';

const dropped = (column: string): SqlFinding => ({
  code: 'api_column_dropped',
  severity: 'breaking',
  message: `Column orders.${column} is dropped.`,
  statement: 2,
});

describe('SQL advice panel', () => {
  afterEach(() => vi.restoreAllMocks());

  // EXC-936: one statement can break several columns the same way.
  test('lists two findings of one kind in one statement apart', () => {
    const errors = vi.spyOn(console, 'error').mockImplementation(() => {});
    const held = { text: 'ALTER TABLE orders DROP COLUMN a, DROP COLUMN b', advice: [dropped('a'), dropped('b')] };

    render(<SqlAdvicePanel held={held} onUseSafe={vi.fn()} onRunAnyway={vi.fn()} onDismiss={vi.fn()} />);

    expect(screen.getByText(/orders\.a is dropped/)).toBeInTheDocument();
    expect(screen.getByText(/orders\.b is dropped/)).toBeInTheDocument();
    expect(screen.getAllByText('Statement 2:')).toHaveLength(2);
    expect(errors.mock.calls.flat().join(' ')).not.toMatch(/same key/);
  });
});

import { afterEach, describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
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

  // EXC-973: a bulk UPDATE can be handed to the batched backfill, which the user then confirms.
  const bulk = (): SqlFinding => ({
    code: 'bulk_write_locks_rows', severity: 'lock', message: 'Run it as a batched backfill.', statement: 1,
    backfill: { sql: 'UPDATE orders SET a = 1', batchSize: 1000, pauseMs: 0 },
  });

  test('offers "Run as batched backfill" and hands over the prefilled request', async () => {
    const onRunAsBackfill = vi.fn();
    const held = { text: 'UPDATE orders SET a = 1', advice: [bulk()] };
    render(<SqlAdvicePanel held={held} onUseSafe={vi.fn()} onRunAnyway={vi.fn()} onDismiss={vi.fn()} onRunAsBackfill={onRunAsBackfill} />);
    await userEvent.click(screen.getByRole('button', { name: 'Run as batched backfill' }));
    expect(onRunAsBackfill).toHaveBeenCalledWith({ sql: 'UPDATE orders SET a = 1', batchSize: 1000, pauseMs: 0 });
  });

  test('no action without a handler, and none for a finding the server gave no offer for', () => {
    const held = { text: 'x', advice: [bulk()] };
    const { rerender } = render(<SqlAdvicePanel held={held} onUseSafe={vi.fn()} onRunAnyway={vi.fn()} onDismiss={vi.fn()} />);
    expect(screen.getByText(/batched backfill/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Run as batched backfill' })).not.toBeInTheDocument();
    const plain = { text: 'x', advice: [{ ...bulk(), backfill: undefined }] };
    rerender(<SqlAdvicePanel held={plain} onUseSafe={vi.fn()} onRunAnyway={vi.fn()} onDismiss={vi.fn()} onRunAsBackfill={vi.fn()} />);
    expect(screen.queryByRole('button', { name: 'Run as batched backfill' })).not.toBeInTheDocument();
  });
});

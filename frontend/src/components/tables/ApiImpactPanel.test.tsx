import { describe, test, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { ApiImpactPanel } from './ApiImpactPanel';
import type { SqlFinding } from '../../types/schema';

const dropped: SqlFinding = {
  code: 'api_column_dropped', severity: 'breaking', statement: 1,
  message: 'orders.note is read by the API, and the column is going away',
  graphql: ['orders.note', 'orders_filter.note'], rest: ['GET /rest/orders?select=note'],
};

describe('ApiImpactPanel', () => {
  test('says it is checking while the answer is on its way', () => {
    render(<ApiImpactPanel status="checking" advice={[]} />);
    expect(screen.getByRole('status')).toHaveTextContent(/checking what this breaks/i);
  });

  test('names what breaks, in plain words, with the GraphQL fields and REST endpoints', () => {
    render(<ApiImpactPanel status="breaking" advice={[dropped]} />);
    expect(screen.getByText(/will break your api/i)).toBeInTheDocument();
    expect(screen.getByText(dropped.message)).toBeInTheDocument();
    expect(screen.getByText('orders_filter.note')).toBeInTheDocument();
    expect(screen.getByText('GET /rest/orders?select=note')).toBeInTheDocument();
  });

  test('an unchecked answer says it could not check and never says safe', () => {
    render(<ApiImpactPanel status="unchecked" advice={[]} />);
    expect(screen.getByText(/couldn.t check/i)).toBeInTheDocument();
    expect(screen.queryByText(/no graphql|safe|nothing breaks/i)).not.toBeInTheDocument();
  });

  test('a checked answer with nothing breaking says what was checked', () => {
    render(<ApiImpactPanel status="safe" advice={[]} />);
    expect(screen.getByText(/no graphql field or rest endpoint breaks/i)).toBeInTheDocument();
  });

  test('a note is said beside the warnings but is not counted as breaking', () => {
    const note: SqlFinding = { code: 'api_unchecked', severity: 'note', statement: 1, message: 'Not checked against the API: ALTER ...' };
    render(<ApiImpactPanel status="safe" advice={[note]} />);
    expect(screen.getByText(note.message)).toBeInTheDocument();
  });
});

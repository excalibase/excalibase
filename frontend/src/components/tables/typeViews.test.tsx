import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { ColumnSchemaView } from './ColumnSchemaView';
import { TableNodeField } from '../schema/TableNodeField';
import type { ColumnInfo } from '../../types/schema';

// A MySQL column as the catalogue answers it: the type already has its length.
const column: ColumnInfo = {
  name: 'title', dataType: 'varchar(40)', characterMaximumLength: 40, nullable: true,
  defaultValue: null, ordinalPosition: 1, numericPrecision: null, numericScale: null,
  primaryKey: false, unique: false, comment: null,
};

describe('a MySQL column type is printed once (EXC-1104)', () => {
  test('in the column list', () => {
    render(<ColumnSchemaView columns={[column]} onDropColumn={vi.fn()} />);
    expect(screen.getByText('varchar(40)')).toBeInTheDocument();
  });

  test('in the schema diagram', () => {
    render(<TableNodeField column={column} isForeignKey={false} />);
    expect(screen.getByText('varchar(40)')).toBeInTheDocument();
  });
});

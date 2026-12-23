import { beforeEach, describe, expect, test, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PermissionEditor } from './PermissionEditor';
import { api } from '../../api/client';
import type { AnyPermission } from '../../api/permissions';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

// A rule that came from the server and was not edited is always saved unchanged with the other changes (EXC-1140).

const COLUMN = ['_eq', '_neq', '_gt', '_gte', '_lt', '_lte', '_like', '_nlike'];
const LISTS = ['_in', '_nin'];
const SESSION = 'X-Excalibase-Role';

const RULES: object[] = [
  ...COLUMN.flatMap((op) => [{ title: { [op]: 'a' } }, { title: { [op]: '' } }, { title: { [op]: '%' } }]),
  ...LISTS.flatMap((op) => [
    { id: { [op]: [] } }, { id: { [op]: [1, 2] } }, { id: { [op]: [true] } }, { id: { [op]: ['a, b', ''] } }, { id: { [op]: 'X-Excalibase-Ids' } },
    { _or: [{ id: { _eq: 1 } }, { id: { [op]: [] } }] }, { [SESSION]: { [op]: [] } }, { [SESSION]: { [op]: ['admin'] } },
  ]),
  { id: { _is_null: true } }, { id: { _is_null: false } }, { [SESSION]: { _eq: 'x' } }, { [SESSION]: { _neq: 'x' } }, { [SESSION]: { _is_null: true } },
  {}, { _and: [] }, { _or: [] }, { _not: {} }, { _not: { id: { _in: [] } } }, { author: {} }, { author: { id: { _eq: 1 } } },
  { _exists: { _table: 'public.t', _where: {} } }, { _not: { _exists: { _table: 'public.t', _where: {} } } },
];

describe('a permission loaded with any rule', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  });

  test.each(RULES.map((rule) => [JSON.stringify(rule), rule]))('%s is saved unchanged when the row limit changes', async (_, rule) => {
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}>
        <PermissionEditor projectId="p" table="posts" role="editor" operation="select" columns={['id', 'title']} onClose={vi.fn()}
          existing={{ filter: rule, columns: '*' } as AnyPermission} />
      </QueryClientProvider>,
    );
    fireEvent.change(screen.getByLabelText('Row limit'), { target: { value: '5' } });
    const save = screen.getByRole('button', { name: 'Save permission' });
    expect(save).toBeEnabled();
    fireEvent.click(save);
    await waitFor(() => expect(api.put).toHaveBeenCalled());
    expect(vi.mocked(api.put).mock.calls[0][1]).toMatchObject({ filter: rule, limit: 5 });
    expect((vi.mocked(api.put).mock.calls[0][1] as { filter: unknown }).filter).toEqual(rule);
  });
});

describe('what opening a stored rule says', () => {
  beforeEach(() => vi.clearAllMocks());

  const open = (filter: object) => render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}>
      <PermissionEditor projectId="p" table="posts" role="editor" operation="select" columns={['id', 'title']} onClose={vi.fn()}
        existing={{ filter, columns: '*' } as AnyPermission} />
    </QueryClientProvider>,
  );

  test.each([{ _and: [] }, { id: { _nin: [] } }])('%j is said to match every row', (filter) => {
    open(filter);
    expect(screen.getByTestId('filter-every-row')).toHaveTextContent('matches every row');
  });

  test.each([{}, { id: { _eq: 1 } }])('%j has no such warning', (filter) => {
    open(filter);
    expect(screen.queryByTestId('filter-every-row')).not.toBeInTheDocument();
  });

  // 2^53 and past it is what a larger stored number reads as after JSON parsing: saving would write that one.
  test('a number that was rounded when it was loaded is not saved', () => {
    open({ id: { _eq: 2 ** 53 } });
    fireEvent.change(screen.getByLabelText('Row limit'), { target: { value: '5' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save permission' }));
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByTestId('filter-error')).toHaveTextContent('9007199254740992');
  });
});

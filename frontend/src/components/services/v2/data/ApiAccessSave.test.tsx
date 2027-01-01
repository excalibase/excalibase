import { beforeEach, describe, test, expect, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { ApiAccessView } from './ApiAccessView';
import { plane, renderTab, resetPlane, settle } from '../dbTabTestKit';

const toasts = vi.hoisted(() => [] as string[]);
vi.mock('sonner', () => {
  const say = (message: string) => toasts.push(message);
  return { toast: { info: say, success: say, error: say } };
});
vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const DOCUMENT = '/provision/p1/permissions/';
const OWN = { filter: { customer_id: { _eq: 'X-Excalibase-User-Id' } }, columns: ['customer_id'] };
const ALL = { filter: {}, columns: '*' };
const RIGHTS = [['select', 'read'], ['insert', 'insert'], ['update', 'update'], ['delete', 'delete']] as const;

type Entry = { table: string; role: string } & Record<string, unknown>;
// The fake server's rules, and the table whose saves it refuses.
let stored: Entry[];
let refused: string;

const publish = () => {
  plane.routes[DOCUMENT] = { projectId: 'p1', version: 2, functions: [], functionPermissions: [], tables: structuredClone(stored) };
};
const ruleOf = (table: string, operation = 'select') => stored.find((entry) => entry.table === table)?.[operation];
function storeRule(table: string, operation: string, rule: unknown) {
  const before = stored.find((entry) => entry.table === table) ?? { table, role: 'user' };
  stored = [...stored.filter((entry) => entry.table !== table), { ...before, [operation]: rule }];
  publish();
}
function partsOf(url: string) {
  const [table, operation] = /tables\/([^/]+)\/roles\/user\/(\w+)/.exec(decodeURIComponent(url))!.slice(1);
  return { table, operation };
}

beforeEach(() => {
  resetPlane();
  toasts.length = 0;
  stored = [];
  refused = '';
  publish();
  plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1' };
  vi.mocked(api.put).mockImplementation(async (url: string, rule: unknown) => {
    const { table, operation } = partsOf(url);
    if (table === refused) throw Object.assign(new Error('refused'), { response: { status: 507, data: { error: 'disk full' } } });
    storeRule(table, operation, rule);
    return { data: rule } as never;
  });
  vi.mocked(api.delete).mockImplementation(async (url: string) => {
    const { table, operation } = partsOf(url);
    storeRule(table, operation, undefined);
    return { data: null } as never;
  });
});

const TWO_TABLES = [{ name: 'orders', schema: 'public' }, { name: 'customers', schema: 'public' }];
const show = (tables = TWO_TABLES) => renderTab(<ApiAccessView projectId="p1" tables={tables} />);
const tick = async (name: string) => userEvent.click(await screen.findByRole('checkbox', { name }));
const saveButton = () => screen.getByRole('button', { name: 'Save rules' });
const pressSave = async () => { await userEvent.click(saveButton()); await settle(); };
const allowAll = async () => { await userEvent.click(screen.getByTestId('modal-confirm')); await settle(); };

// holdTheRules keeps every read of the rules waiting until the returned function is called.
function holdTheRules() {
  let open = () => {};
  const gate = new Promise<void>((resolve) => { open = resolve; });
  const answer = vi.mocked(api.get).getMockImplementation()!;
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === DOCUMENT) await gate;
    return answer(url);
  });
  return () => open();
}

describe('saving rules in API access', () => {
  test('the question starts on Cancel, so Enter pressed again opens nothing', async () => {
    show();
    await tick('orders user read');
    saveButton().focus();
    await userEvent.keyboard('{Enter}');
    await settle();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(screen.getByTestId('modal-cancel')).toHaveFocus();
    await userEvent.keyboard('{Enter}{Enter}');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a double click on "Save rules" asks and opens nothing', async () => {
    show();
    await tick('orders user read');
    await userEvent.dblClick(saveButton());
    await settle();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('four limited rights taken away and given back are all named, none is sent', async () => {
    for (const [operation] of RIGHTS) storeRule('public.orders', operation, OWN);
    show();
    for (const [, word] of RIGHTS) await tick(`orders user ${word}`);
    await pressSave();
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(ruleOf('public.orders')).toBeUndefined();
    for (const [, word] of RIGHTS) await tick(`orders user ${word}`);
    await pressSave();
    expect(within(screen.getByRole('dialog')).getAllByRole('listitem')).toHaveLength(4);
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a table outside "public" is named with its schema, and only the ticked one is saved', async () => {
    show([{ name: 'orders', schema: 'public' }, { name: 'orders', schema: 'app' }]);
    await userEvent.click((await screen.findAllByRole('checkbox', { name: 'orders user read' }))[1]);
    await pressSave();
    expect(screen.getByRole('dialog')).toHaveTextContent('app.orders · user (every signed-in user) · Read');
    await allowAll();
    expect(ruleOf('app.orders')).toEqual(ALL);
    expect(ruleOf('public.orders')).toBeUndefined();
  });

  describe('after a save that was refused half way', () => {
    beforeEach(async () => {
      refused = 'public.customers';
      show();
      await tick('orders user read');
      await tick('customers user read');
      await pressSave();
      await allowAll();
      refused = '';
    });

    test('the next save asks only about what is left and keeps a limit set since', async () => {
      expect(screen.getByTestId('api-access-error')).toHaveTextContent('disk full');
      storeRule('public.orders', 'select', OWN);
      await pressSave();
      const question = screen.getByRole('dialog');
      expect(within(question).getAllByRole('listitem')).toHaveLength(1);
      expect(question).toHaveTextContent('customers');
      await allowAll();
      expect(ruleOf('public.orders')).toEqual(OWN);
      expect(ruleOf('public.customers')).toEqual(ALL);
    });

    test('a right that another person took away since is asked about again', async () => {
      storeRule('public.orders', 'select', undefined);
      vi.mocked(api.put).mockClear();
      await pressSave();
      expect(screen.getByRole('dialog')).toHaveTextContent('orders');
      expect(api.put).not.toHaveBeenCalled();
    });
  });

  test('a right unticked while the rules are still being read is not opened', async () => {
    show();
    await tick('orders user read');
    const answer = holdTheRules();
    await userEvent.click(saveButton());
    await tick('orders user read');
    answer();
    await settle();
    if (screen.queryByRole('dialog')) await allowAll();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('everything was changed by somebody else: the note says so and the table shows their limit', async () => {
    show();
    await tick('orders user read');
    await pressSave();
    storeRule('public.orders', 'select', OWN);
    await allowAll();
    expect(toasts).toEqual(['Nothing was saved: somebody else changed these rules in the meantime. The table shows them as they are now.']);
    expect(screen.getByText(JSON.stringify(OWN.filter))).toBeInTheDocument();
  });

  test('a right ticked while another one is being taken away is not opened by that save', async () => {
    storeRule('public.orders', 'select', OWN);
    show();
    await tick('orders user read');
    const answer = holdTheRules();
    await userEvent.click(saveButton());
    await tick('customers user read');
    answer();
    await settle();
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(api.put).not.toHaveBeenCalled();
  });

  test('Escape and a click beside the question save nothing', async () => {
    show();
    await tick('orders user read');
    await pressSave();
    await userEvent.keyboard('{Escape}');
    await settle();
    expect(screen.queryByRole('dialog')).toBeNull();
    await pressSave();
    await userEvent.click(screen.getByTestId('modal-backdrop'));
    expect(api.put).not.toHaveBeenCalled();
  });
});

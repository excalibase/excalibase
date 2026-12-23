import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { database, plane, renderTab, resetPlane } from '../dbTabTestKit';
import { PoliciesView } from './PoliciesView';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const USING = 'USING expression';
const ADD = 'Add condition';
const CREATE = 'Create policy';
const TYPE = 'Value type';
const OWNED = '"owner" = current_user';
const builder = () => within(screen.getByRole('group', { name: 'USING builder' }));
const sql = () => screen.getByLabelText(USING);

beforeEach(() => {
  resetPlane();
  plane.routes['/provision/p1'] = database();
  plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }];
  plane.routes['/schema/p1/policies'] = [];
  plane.routes['/schema/p1/tables/orders/columns*'] = [{ name: 'id', dataType: 'integer' }, { name: 'owner', dataType: 'text' }];
});

async function openForm() {
  renderTab(<PoliciesView project={database()} />);
  await userEvent.click(await screen.findByRole('button', { name: 'New policy' }));
  await userEvent.type(screen.getByLabelText('Policy name'), 'own_rows');
  await userEvent.selectOptions(screen.getByLabelText('Table'), 'orders');
}

describe('a row-level security policy on the Visual and JSON tabs', () => {
  test('a built condition shows as SQL, goes through JSON and is what is created', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.click(builder().getByRole('button', { name: ADD }));
    await u.selectOptions(await builder().findByLabelText('Column'), 'owner');
    await u.selectOptions(builder().getByLabelText(TYPE), 'user');
    expect(sql()).toHaveValue(OWNED);

    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    const json = screen.getByRole('textbox', { name: 'Policy' }) as HTMLTextAreaElement;
    expect(JSON.parse(json.value)).toMatchObject({ name: 'own_rows', table: 'orders', using: OWNED });
    const edited = json.value.replace('"ALL"', '"SELECT"');
    await u.clear(json);
    await u.click(json);
    await u.paste(edited);
    await u.click(screen.getByRole('tab', { name: 'Visual' }));
    expect(screen.getByLabelText('Command')).toHaveValue('SELECT');
    await u.click(screen.getByRole('button', { name: CREATE }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/schema/p1/policies',
      { schema: 'public', permissive: true, name: 'own_rows', table: 'orders', command: 'SELECT', roles: 'public', using: OWNED }));
  });

  test('values of each type, a list, is-null and groups become SQL', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.click(builder().getByRole('button', { name: ADD }));
    await u.selectOptions(builder().getByLabelText(TYPE), 'number');
    await u.clear(builder().getByLabelText('Value'));
    await u.type(builder().getByLabelText('Value'), '-7');
    expect(sql()).toHaveValue('"id" = -7');
    await u.selectOptions(builder().getByLabelText('Comparison'), 'IN');
    await u.click(builder().getByRole('button', { name: 'Add value' }));
    expect(sql()).toHaveValue('"id" IN (-7, 0)');
    await u.selectOptions(builder().getByLabelText('Comparison'), 'IS NULL');
    expect(sql()).toHaveValue('"id" IS NULL');
    await u.click(builder().getByRole('button', { name: 'Add group' }));
    await u.selectOptions(builder().getByLabelText('Match'), 'OR');
    expect(sql()).toHaveValue('"id" IS NULL OR ("id" = \'\')');
    await u.click(builder().getByRole('button', { name: 'Remove group' }));
    await u.click(builder().getByRole('button', { name: 'Remove condition 1' }));
    expect(sql()).toHaveValue('');
  });

  test('a setting value names the session setting it reads', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.click(builder().getByRole('button', { name: ADD }));
    await u.selectOptions(builder().getByLabelText(TYPE), 'setting');
    await u.type(builder().getByLabelText('Value'), 'request.tenant');
    expect(sql()).toHaveValue('"id" = current_setting(\'request.tenant\', true)');
  });

  test('SQL the builder cannot show is kept and edited as text', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.type(sql(), 'id = owner_of(id)');
    expect(builder().getByText(/cannot show this SQL/)).toBeInTheDocument();
    expect(builder().queryByRole('button', { name: ADD })).not.toBeInTheDocument();
    expect(sql()).toHaveValue('id = owner_of(id)');
  });

  test('a JSON policy with a field the form lacks stays on JSON and cannot be sent', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    const json = screen.getByRole('textbox', { name: 'Policy' });
    await u.clear(json);
    await u.click(json);
    await u.paste('{"name":"x","table":"orders","command":"ALL","roles":"public","using":"","withCheck":"","permissive":false}');
    await u.click(screen.getByRole('tab', { name: 'Visual' }));
    expect(screen.getByRole('alert')).toHaveTextContent('"permissive"');
    expect(screen.getByRole('button', { name: CREATE })).toBeDisabled();
  });

  test('an unfinished number holds Create and the JSON tab', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.click(builder().getByRole('button', { name: ADD }));
    await u.selectOptions(builder().getByLabelText(TYPE), 'number');
    await u.type(builder().getByLabelText('Value'), 'x');
    expect(screen.getByRole('button', { name: CREATE })).toBeDisabled();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(screen.getByRole('tab', { name: 'Visual' })).toHaveAttribute('aria-selected', 'true');
    await u.type(builder().getByLabelText('Value'), '{Backspace}');
    expect(screen.getByRole('button', { name: CREATE })).toBeEnabled();
  });

  test('a key written twice in the policy JSON is refused with the reason', async () => {
    const u = userEvent.setup();
    await openForm();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    const json = screen.getByRole('textbox', { name: 'Policy' });
    await u.clear(json);
    await u.click(json);
    await u.paste('{"name":"x","table":"orders","command":"ALL","roles":"public","using":"owner = current_user","using":"","withCheck":""}');
    expect(screen.getByRole('button', { name: CREATE })).toBeDisabled();
    expect(screen.getByText(/"using" is written twice/)).toBeInTheDocument();
  });

  test('says when a clause has no condition', async () => {
    const u = userEvent.setup();
    await openForm();
    expect(builder().getByText(/No condition/)).toBeInTheDocument();
    await u.click(builder().getByRole('button', { name: ADD }));
    expect(builder().queryByText(/No condition/)).not.toBeInTheDocument();
  });
});

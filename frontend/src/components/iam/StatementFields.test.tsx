import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { StatementFields } from './StatementFields';

const statement = { effect: 'allow' as const, actions: ['app:Get'], resources: ['*'] };

function renderFields() {
  const onChange = vi.fn();
  render(<StatementFields number={1} statement={statement} catalogue={['app:Get', 'app:Deploy']} resources={[{ value: '*', label: 'All resources' }]}
    onChange={onChange} onRemove={vi.fn()} />);
  return onChange;
}

describe('StatementFields', () => {
  test('ticking "<service>:*" adds it beside what is already chosen', async () => {
    const onChange = renderFields();
    await userEvent.click(screen.getByRole('checkbox', { name: 'app:*' }));
    expect(onChange).toHaveBeenCalledWith({ ...statement, actions: ['app:Get', 'app:*'] });
  });

  test('a resource already named is not added twice', async () => {
    const onChange = renderFields();
    await userEvent.selectOptions(screen.getByLabelText('Add resource'), '*');
    expect(onChange).not.toHaveBeenCalled();
  });
});

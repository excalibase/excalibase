import { describe, expect, test } from 'vitest';
import { buildPermission, formErrors, hasErrors, initialForm } from './permissionForm';

// EXC-1068: the engine refuses a project's whole permission document when an
// update permission carries no "check", so the editor must never send one.
describe('an update permission always carries a check', () => {
  const filled = () => ({ ...initialForm('update', undefined), filter: '{}', columns: '*' as const });

  test('an update with no check chosen cannot be saved', () => {
    const errors = formErrors('update', filled());
    expect(errors.check).toContain('Choose a row check');
    expect(hasErrors(errors)).toBe(true);
  });

  test('a blank check is refused too', () => {
    expect(formErrors('update', { ...filled(), check: '   ' }).check).toBeTruthy();
  });

  test('a chosen check is sent with the update', () => {
    const form = { ...filled(), check: '{}' };
    expect(hasErrors(formErrors('update', form))).toBe(false);
    expect(buildPermission('update', form)).toEqual({ filter: {}, check: {}, columns: '*' });
  });

  test('an older stored update without a check opens with {} so saving it repairs it', () => {
    const form = initialForm('update', { filter: { owner_id: { _eq: 'X-Excalibase-User-Id' } }, columns: ['title'] } as never);
    expect(form.check).toBe('{}');
    expect(buildPermission('update', { ...form, filter: '{}' })).toHaveProperty('check', {});
  });

  test('an insert needs a check as well', () => {
    expect(formErrors('insert', { ...initialForm('insert', undefined), columns: '*' }).check).toBeTruthy();
  });
});

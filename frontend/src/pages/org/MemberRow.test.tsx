import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemberRow } from './MemberRow';

const MEMBER = { orgId: 'o1', userId: 'u-two', role: 'owner', email: 'two@x.test', username: 'two' };

function setup(busy: boolean) {
  render(
    <table><tbody>
      <MemberRow orgId="o1" member={MEMBER} viewer={{ userId: 'u-me', isOwner: true, accountableId: 'u-me', members: [MEMBER] }} canRole canRemove showAccess={false}
        busy={busy} expanded={false} onRole={vi.fn()} onRemove={vi.fn()} onPolicies={vi.fn()} onHoldPolicy={vi.fn()} onPoliciesChanged={vi.fn()} />
    </tbody></table>,
  );
}

describe('a row of another Owner, seen by an Owner', () => {
  test.each([false, true])('its role box and Remove wait while a change is on its way: %s', (busy) => {
    setup(busy);
    for (const control of [screen.getByRole('combobox', { name: 'Role for two' }), screen.getByRole('button', { name: 'Remove two' })]) {
      expect((control as HTMLSelectElement).disabled).toBe(busy);
    }
  });
});

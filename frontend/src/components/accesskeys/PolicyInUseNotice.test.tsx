import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PolicyInUseNotice } from './PolicyInUseNotice';
import { api } from '../../api/client';
import { policyDeleteFailure } from '../../api/keyPolicies';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const conflict = { response: { status: 409, data: { error: 'policy is used by access keys', status: 409, keyIds: ['EXCKA', 'EXCKB'] } } };

describe('policyDeleteFailure', () => {
  test('a 409 with key ids lists them', () => {
    expect(policyDeleteFailure(conflict)).toEqual({ kind: 'in-use', keyIds: ['EXCKA', 'EXCKB'], message: 'policy is used by access keys' });
  });

  test('a 409 with no key ids is an ordinary failure with the server words', () => {
    const plain = { response: { status: 409, data: { error: 'someone holds it' } } };
    expect(policyDeleteFailure(plain)).toEqual({ kind: 'failed', message: 'someone holds it' });
  });

  test('any other failure keeps the fallback', () => {
    expect(policyDeleteFailure(new Error('x'))).toEqual({ kind: 'failed', message: 'Could not delete the policy' });
  });
});

describe('PolicyInUseNotice', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists the keys that use the policy and tells how to free it', () => {
    render(<PolicyInUseNotice policyName="Deploy only" keyIds={['EXCKA', 'EXCKB']} />);
    const notice = screen.getByRole('alert');
    expect(notice).toHaveTextContent(/deploy only/i);
    expect(within(notice).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['EXCKA', 'EXCKB']);
    expect(notice).toHaveTextContent(/revoke these keys/i);
  });
});

describe('useDeletePolicy', () => {
  test('deleting answers 409 with the key ids', async () => {
    const { useDeletePolicy } = await import('../../api/keyPolicies');
    vi.mocked(api.delete).mockRejectedValue(conflict);
    function Probe() {
      const del = useDeletePolicy('org-1');
      return <button onClick={() => del.mutate('pol-1')}>{del.error ? policyDeleteFailure(del.error).kind : 'idle'}</button>;
    }
    render(<QueryClientProvider client={new QueryClient()}><Probe /></QueryClientProvider>);
    await userEvent.setup().click(screen.getByRole('button'));
    await waitFor(() => expect(screen.getByRole('button')).toHaveTextContent('in-use'));
    expect(api.delete).toHaveBeenCalledWith('/orgs/org-1/iam/policies/pol-1');
  });
});

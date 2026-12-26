import { render, screen } from '@testing-library/react';
import { describe, expect, test } from 'vitest';
import { ProviderRefusal } from './ProviderSignIn';

describe('ProviderRefusal', () => {
  test('an organization that takes nobody new is said as that, not as a bad invite', () => {
    render(<ProviderRefusal reason="invite_paused" />);
    expect(screen.getByRole('alert')).toHaveTextContent('This organization is not taking new people at the moment. Ask the person who invited you.');
  });
});

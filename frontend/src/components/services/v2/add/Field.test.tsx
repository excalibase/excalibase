import { describe, test, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Field } from './Field';

describe('Field', () => {
  test('the hint describes the control', () => {
    render(<Field id="x" label="Port" hint="The port your app listens on."><input id="x" /></Field>);
    expect(screen.getByLabelText('Port')).toHaveAccessibleDescription('The port your app listens on.');
    expect(screen.getByLabelText('Port')).not.toHaveAttribute('aria-invalid');
  });
  test('an error is announced, describes the control and marks it invalid', () => {
    render(<Field id="x" label="Port" hint="hint" error="Port must be a number."><input id="x" /></Field>);
    expect(screen.getByRole('alert')).toHaveTextContent('Port must be a number.');
    const input = screen.getByLabelText('Port');
    expect(input).toHaveAttribute('aria-invalid', 'true');
    expect(input).toHaveAccessibleDescription('Port must be a number.');
  });
  test('works on a select too', () => {
    render(<Field id="s" label="Engine" error="Choose one."><select id="s"><option>a</option></select></Field>);
    expect(screen.getByLabelText('Engine')).toHaveAttribute('aria-invalid', 'true');
  });
});

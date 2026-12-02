import { describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TemplateInputs, inputsFilled } from './TemplateInputs';

const INPUTS = [{ name: 'TUNNEL_TOKEN', label: 'Tunnel token', description: 'Your tunnel token.' }];

describe('TemplateInputs', () => {
  it('renders each input as a masked field and reports typing', async () => {
    const onChange = vi.fn();
    render(<TemplateInputs templateId="t" inputs={INPUTS} values={{}} onChange={onChange} />);
    const field = screen.getByLabelText('Tunnel token');
    expect(field).toHaveAttribute('type', 'password');
    await userEvent.type(field, 'a');
    expect(onChange).toHaveBeenCalledWith('TUNNEL_TOKEN', 'a');
  });

  it('counts an input as filled only when it holds one word', () => {
    expect(inputsFilled(INPUTS, {})).toBe(false);
    expect(inputsFilled(INPUTS, { TUNNEL_TOKEN: 'two words' })).toBe(false);
    expect(inputsFilled(INPUTS, { TUNNEL_TOKEN: 'abc' })).toBe(true);
  });
});

import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { AccountTimingChoice, DeleteNowWordsField, isDeleteNowWords } from './AccountTimingChoice';

describe('isDeleteNowWords', () => {
  test.each(['delete now', ' Delete  NOW ', 'DELETE NOW'])('%j says it', (typed) => expect(isDeleteNowWords(typed)).toBe(true));
  test.each(['', 'delete', 'delete later', 'deletenow'])('%j does not', (typed) => expect(isDeleteNowWords(typed)).toBe(false));
});

describe('AccountTimingChoice', () => {
  test('waiting is checked by default and delete now reports the choice', async () => {
    const onChange = vi.fn();
    render(<AccountTimingChoice now={false} onChange={onChange} />);
    expect(screen.getByTestId('delete-timing-wait')).toBeChecked();
    await userEvent.setup().click(screen.getByTestId('delete-timing-now'));
    expect(onChange).toHaveBeenCalledWith(true);
  });
});

describe('DeleteNowWordsField', () => {
  test('typing reports the text', async () => {
    const onChange = vi.fn();
    render(<DeleteNowWordsField value="" onChange={onChange} />);
    await userEvent.setup().type(screen.getByLabelText(/type the words/i), 'd');
    expect(onChange).toHaveBeenCalledWith('d');
  });
});

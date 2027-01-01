import { useState, type SyntheticEvent } from 'react';

// What somebody types into a date or date-time field. Half typed, the field's value is empty, so the browser's own mark
// (badInput) tells it from an empty one; it comes without a change event. A year of five or six digits is no date either.
export function useTypedDate() {
  const [value, setValue] = useState('');
  const [half, setHalf] = useState(false);
  const read = ({ currentTarget }: SyntheticEvent<HTMLInputElement>) => {
    setValue(currentTarget.value);
    setHalf(currentTarget.validity.badInput);
  };
  const wrong = half || (value !== '' && !/^\d{4}-/.test(value));
  return {
    value,
    half,
    problem: wrong ? 'This is not a complete date: fill in every part, and write the year with four digits.' : null,
    // The field is taken away: what was half typed goes with it.
    forgetHalf: () => setHalf(false),
    field: { value, onChange: read, onKeyUp: read, onBlur: read },
  };
}

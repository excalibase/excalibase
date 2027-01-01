import { useId, useState, type SyntheticEvent } from 'react';

const isWrong = (value: string, half: boolean) => half || (value !== '' && !/^\d{4}-/.test(value));

// What somebody types into a date or date-time field. Half typed, the field's value is empty, so the browser's own mark
// (badInput) tells it from an empty one; it comes without a change event. A year of five or six digits is no date either.
export function useTypedDate() {
  const [value, setValue] = useState('');
  const [half, setHalf] = useState(false);
  // Said once the field is left, and no longer when the date is right: in the middle of typing every date is half.
  const [said, setSaid] = useState(false);
  const problemId = useId();
  const read = ({ type, currentTarget }: SyntheticEvent<HTMLInputElement>) => {
    const nowWrong = isWrong(currentTarget.value, currentTarget.validity.badInput);
    setValue(currentTarget.value);
    setHalf(currentTarget.validity.badInput);
    setSaid((before) => nowWrong && (before || type === 'blur'));
  };
  const wrong = isWrong(value, half);
  const problem = wrong && said ? 'This is not a complete date: fill in every part, and write the year with four digits.' : null;
  return {
    value,
    half,
    wrong,
    problem,
    problemId,
    // The field is taken away: what was half typed goes with it.
    forgetHalf: () => { setHalf(false); setSaid(isWrong(value, false)); },
    // onInput too: a half typed field that is emptied in one go had no value before, so React sees no change.
    field: { value, onChange: read, onInput: read, onKeyUp: read, onBlur: read, 'aria-invalid': problem !== null, 'aria-describedby': problem ? problemId : undefined },
  };
}

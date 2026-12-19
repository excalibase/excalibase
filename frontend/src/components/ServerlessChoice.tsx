import { ServerlessExperimental } from './ServerlessExperimental';

interface ServerlessChoiceProps {
  readonly value: boolean;
  readonly onChange: (serverless: boolean) => void;
}

const OPTIONS: { serverless: boolean; label: string; note: string }[] = [
  { serverless: true, label: 'Serverless', note: 'sleeps when idle and wakes on the next connection, in a few seconds' },
  { serverless: false, label: 'Always-on', note: 'runs all the time and answers at once' },
];

// ServerlessChoice picks whether a new database sleeps when idle (EXC-996). The
// price is the same; the plan sets which one starts selected.
export function ServerlessChoice({ value, onChange }: ServerlessChoiceProps) {
  return (
    <fieldset className="mt-3 text-xs text-text-secondary" data-testid="provision-serverless">
      <legend>Availability</legend>
      <ServerlessExperimental />
      {OPTIONS.map((option) => (
        <label key={option.label} className="block mt-1">
          <input
            type="radio"
            name="provision-serverless"
            checked={value === option.serverless}
            onChange={() => onChange(option.serverless)}
            data-testid={option.serverless ? 'provision-serverless-on' : 'provision-serverless-off'}
          />
          <span className="ml-2 text-text-primary">{option.label}</span>
          <span className="ml-1 text-text-tertiary">{option.note}</span>
        </label>
      ))}
      <span className="block mt-1 text-text-tertiary">The price is the same either way.</span>
    </fieldset>
  );
}

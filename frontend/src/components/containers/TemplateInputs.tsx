import type { TemplateInput } from '../../api/appTemplates';

// A typed-in value is one word of printable characters, as the server holds it (EXC-926).
const ONE_WORD = /^\S+$/;

export function inputsFilled(inputs: readonly TemplateInput[], values: Readonly<Record<string, string>>): boolean {
  return inputs.every((input) => ONE_WORD.test(values[input.name] ?? ''));
}

// Hidden fields for a template's typed-in values; they are sent once with the deploy and never shown back.
export function TemplateInputs({ templateId, inputs, values, onChange }: {
  readonly templateId: string;
  readonly inputs: readonly TemplateInput[];
  readonly values: Readonly<Record<string, string>>;
  readonly onChange: (name: string, value: string) => void;
}) {
  return (
    <div className="mt-2 space-y-2" data-testid="template-inputs">
      {inputs.map((input) => {
        const id = `template-input-${templateId}-${input.name}`;
        return (
          <div key={input.name}>
            <label htmlFor={id} className="block text-xs font-medium text-text-primary">{input.label}</label>
            <input
              id={id}
              type="password"
              autoComplete="off"
              spellCheck={false}
              className="mt-1 w-full rounded-md border border-border-primary bg-surface-card px-2 py-1 font-mono text-xs text-text-primary"
              value={values[input.name] ?? ''}
              onChange={(event) => onChange(input.name, event.target.value)}
            />
            {input.description && <p className="mt-0.5 text-xs text-text-secondary">{input.description}</p>}
          </div>
        );
      })}
      <p className="text-xs text-text-tertiary">Kept as secrets of the app; Excalibase never shows them again.</p>
    </div>
  );
}

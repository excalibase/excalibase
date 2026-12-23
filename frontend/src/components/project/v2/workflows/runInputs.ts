import type { WorkflowInput } from '../../../../api/workflows';

export const inputLabel = (input: WorkflowInput) => `${input.id} (${input.type}${input.required ? ', required' : ''})`;

export const defaultText = (input: WorkflowInput): string => {
  if (input.default === undefined) return '';
  return typeof input.default === 'string' ? input.default : JSON.stringify(input.default);
};

// The values to send: a field left empty is left out, so the server applies the default or refuses it.
export function runValues(inputs: readonly WorkflowInput[], typed: Readonly<Record<string, string>>): Record<string, unknown> {
  return Object.fromEntries(inputs.flatMap((input) => {
    const text = typed[input.id] ?? '';
    return text === '' ? [] : [[input.id, value(input, text)]];
  }));
}

// What cannot be read is sent as typed, and the server says why it is refused.
function value(input: WorkflowInput, text: string): unknown {
  if (input.type === 'STRING' || input.type === 'DATE') return text;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

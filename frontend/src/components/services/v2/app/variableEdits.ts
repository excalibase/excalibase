import type { App, AppSubmission, EnvVar, VarKind } from '../../../../api/apps';
import { emptyEnvRow, initialValues, toAppSubmission, validateAppForm, type AppFormValues, type EnvRow } from '../../../containers/appFormModel';

export interface VariableView {
  readonly name: string;
  readonly kind: 'Reference' | 'Secret' | 'Plain';
  readonly value: string;
}

export interface VariableDraft {
  readonly name?: string;
  readonly kind: VarKind;
  readonly value?: string;
  // Which variable of the database a reference reads.
  readonly variable?: string;
  // The database it reads, as the app refers to it.
  readonly source?: string;
}

export type EditResult = { readonly submission: AppSubmission } | { readonly error: string };

const MASK = '••••••••';

const view = (v: EnvVar): VariableView => {
  if (v.kind === 'reference' && v.reference) {
    return { name: v.name, kind: 'Reference', value: `Reference: ${v.reference.sourceName} → ${v.reference.variable}` };
  }
  if (v.kind === 'secret') return { name: v.name, kind: 'Secret', value: MASK };
  return { name: v.name, kind: 'Plain', value: v.value ?? 'Hidden for your role' };
};

export const describeVariables = (env: readonly EnvVar[]): VariableView[] => env.map(view);

function rowFrom(draft: VariableDraft, base: EnvRow): EnvRow {
  return {
    ...base,
    name: draft.name ?? base.name,
    kind: draft.kind,
    value: draft.kind === 'literal' ? (draft.value ?? '') : '',
    variable: draft.variable ?? base.variable,
    source: draft.source ?? base.source,
    secretValue: draft.kind === 'secret' ? (draft.value ?? '') : '',
    replacing: draft.kind === 'secret' && (draft.value ?? '') !== '',
  };
}

// The app as the form would send it with its variables changed, held to the form's rules for variables only:
// an old image without a tag is not this edit's business.
function submit(app: App, databaseName: string | undefined, change: (rows: EnvRow[]) => EnvRow[] | string): EditResult {
  const values: AppFormValues = initialValues(app);
  const rows = change(values.env);
  if (typeof rows === 'string') return { error: rows };
  const next = { ...values, env: rows };
  const problems = validateAppForm(next, Math.max(1, Number(next.replicas)), databaseName).env;
  const first = problems ? Object.values(problems)[0] : undefined;
  if (first) return { error: first };
  return { submission: toAppSubmission(next, databaseName, app.internal === true) };
}

export const addVariable = (app: App, draft: VariableDraft, databaseName: string | undefined): EditResult =>
  submit(app, databaseName, (rows) => [...rows, rowFrom(draft, { ...emptyEnvRow(), source: databaseName })]);

export const editVariable = (app: App, name: string, draft: VariableDraft, databaseName: string | undefined): EditResult =>
  submit(app, databaseName, (rows) => {
    if (!rows.some((row) => row.name === name)) return `${name} is no longer one of this app's variables. Reload the app.`;
    return rows.map((row) => (row.name === name ? rowFrom({ ...draft, name }, row) : row));
  });

export const removeVariable = (app: App, name: string, databaseName: string | undefined): EditResult =>
  submit(app, databaseName, (rows) => rows.filter((row) => row.name !== name));

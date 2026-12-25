import { Plus, Trash2 } from 'lucide-react';
import { DATABASE_VARIABLES, MYSQL_DATABASE_VARIABLES, type VarKind } from '../../api/apps';
import type { SharedNames } from '../../api/projectDatabases';
import { databaseLabel } from './databaseLabel';
import { emptyEnvRow, looksSecret, needsSecretValue, type EnvRow } from './appFormModel';
import { PORT_VARIABLE_NOTE } from './pipelineCopy';
import { cn } from '../../utils/cn';

export const inputClass =
  'inp w-full py-2 placeholder-text-tertiary';

interface EnvVarEditorProps {
  readonly rows: EnvRow[];
  readonly errors?: Record<number, string>;
  readonly databaseName?: string;
  readonly shared?: SharedNames;
  readonly mysql?: boolean;
  readonly onChange: (rows: EnvRow[]) => void;
}

interface RowProps {
  readonly index: number;
  readonly row: EnvRow;
  readonly databaseName?: string;
  readonly shared?: SharedNames;
  readonly mysql?: boolean;
  readonly update: (patch: Partial<EnvRow>) => void;
}

const smallButton =
  'px-2.5 py-1.5 text-xs rounded-lg border border-border-primary text-text-secondary hover:bg-surface-hover transition-colors whitespace-nowrap';

// The value is never shown: a stored secret reads "Set" and can only be
// replaced by typing a new one.
function SecretField({ index, row, update }: Omit<RowProps, 'databaseName' | 'shared' | 'mysql'>) {
  if (!needsSecretValue(row)) {
    return (
      <div className="flex items-center gap-2 flex-1 min-w-0">
        <span className="text-sm text-text-secondary" data-testid={`env-secret-set-${index}`}>
          ••••••• Set
        </span>
        <button
          type="button"
          onClick={() => update({ replacing: true, secretValue: '' })}
          className={smallButton}
          data-testid={`env-secret-replace-${index}`}
        >
          Replace
        </button>
      </div>
    );
  }
  return (
    <div className="flex items-center gap-2 flex-1 min-w-0">
      <input
        type="password"
        autoComplete="new-password"
        aria-label={`Secret value for variable ${index + 1}`}
        placeholder={row.storedSecret ? 'new secret value' : 'secret value'}
        value={row.secretValue}
        onChange={(e) => update({ secretValue: e.target.value })}
        className={inputClass}
        data-testid={`env-secret-value-${index}`}
      />
      {row.storedSecret && row.name === row.storedName && (
        <button
          type="button"
          onClick={() => update({ replacing: false, secretValue: '' })}
          className={smallButton}
          data-testid={`env-secret-keep-${index}`}
        >
          Keep current
        </button>
      )}
    </div>
  );
}

function ValueField({ index, row, databaseName, shared, mysql, update }: RowProps) {
  const source = row.source ?? databaseName;
  if (row.kind === 'reference') {
    return (
      <div className="flex items-center gap-2 flex-1 min-w-[16rem]">
        <span className="text-xs text-text-tertiary whitespace-nowrap">
          database {source ? databaseLabel(source, shared) : '(none)'} ·
        </span>
        <select
          aria-label={`Database value for variable ${index + 1}`}
          value={row.variable}
          onChange={(e) => update({ variable: e.target.value })}
          className={inputClass}
          data-testid={`env-variable-${index}`}
        >
          {(mysql ? MYSQL_DATABASE_VARIABLES : DATABASE_VARIABLES).map((name) => (
            <option key={name} value={name}>
              {name}
            </option>
          ))}
        </select>
      </div>
    );
  }
  if (row.kind === 'secret') return <SecretField index={index} row={row} update={update} />;
  return (
    <input
      aria-label={`Value for variable ${index + 1}`}
      placeholder="https://api.example.com"
      value={row.value}
      onChange={(e) => update({ value: e.target.value })}
      className={cn(inputClass, 'flex-1 min-w-0')}
      data-testid={`env-value-${index}`}
    />
  );
}

export function EnvVarEditor({ rows, errors, databaseName, shared, mysql, onChange }: EnvVarEditorProps) {
  const updateRow = (index: number, patch: Partial<EnvRow>) =>
    onChange(rows.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  const removeRow = (index: number) => onChange(rows.filter((_, i) => i !== index));

  return (
    <div className="space-y-2" data-testid="env-editor">
      {rows.length === 0 && (
        <p className="text-sm text-text-tertiary">
          No variables yet. Your container starts with none of its own.
        </p>
      )}
      {rows.map((row, index) => (
        <div key={row.id} data-testid={`env-row-${index}`}>
          <div className="flex flex-wrap items-center gap-2">
            <input
              aria-label={`Name of variable ${index + 1}`}
              placeholder="API_BASE_URL"
              value={row.name}
              onChange={(e) =>
                updateRow(index, looksSecret(e.target.value) && row.kind === 'literal'
                  ? { name: e.target.value, kind: 'secret' }
                  : { name: e.target.value })}
              className={cn(inputClass, 'font-mono w-72 max-w-full')}
              data-testid={`env-name-${index}`}
            />
            <select
              aria-label={`Kind of variable ${index + 1}`}
              value={row.kind}
              onChange={(e) => updateRow(index, { kind: e.target.value as VarKind })}
              className={cn(inputClass, 'w-60 max-w-full')}
              data-testid={`env-kind-${index}`}
            >
              <option value="literal" disabled={looksSecret(row.name)}>
                Plain value (visible to Developers)
              </option>
              <option value="reference" disabled={!databaseName && !row.source}>
                Database connection
              </option>
              <option value="secret">Secret</option>
            </select>
            <ValueField
              index={index}
              row={row}
              databaseName={databaseName}
              shared={shared}
              mysql={mysql}
              update={(patch) => updateRow(index, patch)}
            />
            <button
              type="button"
              onClick={() => removeRow(index)}
              aria-label={`Remove variable ${index + 1}`}
              className="p-2 rounded-lg text-text-tertiary hover:text-bad-text hover:bg-surface-hover"
              data-testid={`env-remove-${index}`}
            >
              <Trash2 className="w-4 h-4" />
            </button>
          </div>
          {row.name === 'PORT' && <p className="mt-1 text-xs text-text-tertiary">{PORT_VARIABLE_NOTE}</p>}
          {errors?.[index] && <p className="mt-1 text-xs text-bad-text">{errors[index]}</p>}
        </div>
      ))}
      <button
        type="button"
        onClick={() => onChange([...rows, emptyEnvRow()])}
        className="inline-flex items-center gap-1.5 px-3 py-1.5 text-sm rounded-lg border border-border-primary text-text-secondary hover:bg-surface-hover transition-colors"
        data-testid="env-add"
      >
        <Plus className="w-4 h-4" /> Add variable
      </button>
    </div>
  );
}

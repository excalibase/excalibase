import type { SharedNames } from '../../api/projectDatabases';
import { emptyEnvRow, type EnvRow } from './appFormModel';
import { databaseLabel } from './databaseLabel';

interface AppDatabasesPickerProps {
  // What a variable writes to read each database, the first database first.
  readonly databases: readonly string[];
  readonly shared?: SharedNames;
  // The project's first database: a reference that names none reads it.
  readonly firstDatabase?: string;
  readonly rows: EnvRow[];
  readonly onChange: (rows: EnvRow[]) => void;
}

const DEFAULT_VARIABLE = 'DATABASE_URL';

const sourceOf = (row: EnvRow, firstDatabase?: string) => row.source ?? firstDatabase;
const readsDatabase = (row: EnvRow, database: string, firstDatabase?: string) =>
  row.kind === 'reference' && sourceOf(row, firstDatabase) === database;

// The first database keeps the plain DATABASE_URL; another gets its own name in front.
function variableFor(name: string, first: boolean, taken: ReadonlySet<string>): string {
  const base = first ? DEFAULT_VARIABLE : `${name.toUpperCase().replace(/\W/g, '_')}_${DEFAULT_VARIABLE}`;
  if (!taken.has(base)) return base;
  let suffix = 2;
  while (taken.has(`${base}_${suffix}`)) suffix += 1;
  return `${base}_${suffix}`;
}

// Which of the project's databases the app reads (EXC-946). Each tick is one variable of the
// app, the same as a row added by hand, so the variables below stay the one place to see them all.
export function AppDatabasesPicker({ databases, shared, firstDatabase, rows, onChange }: AppDatabasesPickerProps) {
  const toggle = (database: string, on: boolean) => {
    if (!on) {
      onChange(rows.filter((row) => !readsDatabase(row, database, firstDatabase)));
      return;
    }
    const name = variableFor(shared?.[database]?.name ?? database, database === firstDatabase,
      new Set(rows.map((row) => row.name)));
    onChange([...rows, { ...emptyEnvRow(), name, kind: 'reference', variable: DEFAULT_VARIABLE, source: database }]);
  };
  return (
    <fieldset className="space-y-1.5" data-testid="app-databases">
      <legend className="text-sm font-medium text-text-primary">Databases</legend>
      <p className="text-xs text-text-tertiary">The databases of this project this app reads. Each one adds a connection variable below.</p>
      {databases.map((database) => (
        <label key={database} className="flex items-center gap-2 text-sm text-text-secondary">
          <input
            type="checkbox"
            checked={rows.some((row) => readsDatabase(row, database, firstDatabase))}
            onChange={(event) => toggle(database, event.target.checked)}
          />
          {databaseLabel(database, shared)}
        </label>
      ))}
    </fieldset>
  );
}

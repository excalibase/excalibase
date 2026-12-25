import { usePostgresCatalog } from '../../../../api/postgresCatalog';
import { useMySQLCatalog } from '../../../../api/mysqlCatalog';
import { useMySQLOffered } from '../../../../hooks/useDeploymentMode';
import { Field } from './Field';
import { engineOptions } from './engineOptions';
import { MYSQL_BETA_NOTE } from '../../../../utils/engine';

interface Props {
  readonly engine: string;
  readonly password: string;
  readonly passwordError?: string;
  readonly onEngine: (engine: string) => void;
  readonly onPassword: (password: string) => void;
}

// The one choice the platform will not make: the engine and version the data lives on for the life of the project.
export function DatabaseFields({ engine, password, passwordError, onEngine, onPassword }: Props) {
  const pg = usePostgresCatalog();
  const mysqlOffered = useMySQLOffered();
  const mysql = useMySQLCatalog(mysqlOffered);
  const options = engineOptions(pg.data, mysql.data, mysqlOffered);
  const failed = (pg.error ?? mysql.error) != null;
  const unchosen = engine === '' && !failed ? 'Fixed for the life of the project, so it is yours to choose.' : undefined;
  const hint = engine.startsWith('mysql:') ? MYSQL_BETA_NOTE : unchosen;
  return (
    <div className="flex flex-wrap gap-3 px-5 pb-4">
      <Field id="add-engine" className="flex-1 basis-56" label="Engine and version" error={failed ? 'The supported versions could not be loaded. Close this and try again.' : undefined} hint={hint}>
        <select id="add-engine" className="inp" value={engine} onChange={(event) => onEngine(event.target.value)}>
          <option value="">{pg.isLoading ? 'Loading versions…' : 'Choose an engine and version'}</option>
          {options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
        </select>
      </Field>
      <Field id="add-db-password" className="flex-1 basis-56" label="Database password" note="optional" hint="Leave it blank and we generate a strong one. It is shown once, so save it when it appears." error={passwordError} errorTestId="password-error">
        <input id="add-db-password" className="inp" type="password" autoComplete="new-password" placeholder="Generate for me" value={password} onChange={(event) => onPassword(event.target.value)} aria-invalid={passwordError ? true : undefined} />
      </Field>
    </div>
  );
}

import { CopyButton } from './services/v2/connect/CopyRow';

const LOAD_COMMAND = 'pg_restore --no-owner --no-privileges -d "<connection string>" snapshot.dump';

// A file downloaded before EXC-1334 also holds the platform's own objects. Each
// is named as a whole table-of-contents line: its type and name, and the
// platform's login as owner at the end, so a customer's object with a like name
// stays. The server's load test reads this line and runs it.
const OLDER_FILE_COMMAND =
  "pg_restore -l snapshot.dump | grep -vE '^[0-9]+; [0-9]+ [0-9]+ ((SCHEMA - excalibase(_cdc|_claim)?|(ACL|COMMENT) - SCHEMA excalibase(_cdc|_claim)?|(ACL|COMMENT|CONSTRAINT|DEFAULT|DEFAULT ACL|FK CONSTRAINT|FUNCTION|INDEX|SEQUENCE|SEQUENCE OWNED BY|SEQUENCE SET|TABLE|TABLE DATA|TRIGGER|TYPE|VIEW) excalibase(_cdc|_claim)? .*|EVENT TRIGGER - excalibase_.*|PUBLICATION - cdc_watcher_pub|PUBLICATION TABLE .* cdc_watcher_pub .*) (postgres|cdc_watcher)|EXTENSION - (pg_stat_statements|pgaudit|pg_freespacemap) |COMMENT - EXTENSION (pg_stat_statements|pgaudit|pg_freespacemap|vector|postgis) )$' > load.list && pg_restore --no-owner --no-privileges -L load.list -d \"<connection string>\" snapshot.dump";

function Command({ command, label }: { readonly command: string; readonly label: string }) {
  return (
    <div className="flex items-start gap-2 max-md:flex-wrap">
      <code className="min-w-0 flex-1 break-all rounded-md border border-border-secondary bg-bg-input px-2 py-1.5 font-mono text-text-primary">{command}</code>
      <CopyButton value={command} label={label} />
    </div>
  );
}

// How a downloaded Postgres snapshot is loaded, shown wherever one is downloaded (EXC-1334).
export function SnapshotLoadHelp() {
  return (
    <div className="space-y-2 text-xs text-text-secondary" data-testid="snapshot-load-help">
      <p>
        To load it into a new Excalibase project or a Postgres of your own, run this with <code className="font-mono">pg_restore</code>{' '}
        of the same Postgres version or newer. The connection string is that database&apos;s own, with its password (for a
        project: the Connect tab).
      </p>
      <Command command={LOAD_COMMAND} label="Copy load command" />
      <p>
        Not in the file: your app&apos;s users, database logins, scheduled functions, cron jobs, realtime switches, and the
        audit and query statistics extensions. The command does not apply grants, revokes or table owners, so access you took away with REVOKE is back after the load until you revoke it again. Create any login your
        row policies name before you load. If the database uses vector or postgis, turn it on in the new project first.
      </p>
      <p>
        Loaded tables belong to your own login: change them over your own connection. A table with row-level security can
        look empty in Studio until a policy lets Studio read it.
      </p>
      <details>
        <summary className="cursor-pointer text-text-tertiary">A file downloaded earlier stops with errors?</summary>
        <div className="mt-2"><Command command={OLDER_FILE_COMMAND} label="Copy older file command" /></div>
        <p className="mt-2">
          The command knows the platform&apos;s objects by their names together with their owner, <code className="font-mono">postgres</code>{' '}
          or <code className="font-mono">cdc_watcher</code>, which no login of yours is. An error that the schema{' '}
          <code className="font-mono">extensions</code> already exists is harmless.
        </p>
      </details>
    </div>
  );
}

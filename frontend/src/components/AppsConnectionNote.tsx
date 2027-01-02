// The one sentence that says how an app gets at a database. Nothing adds the variable for the customer.
export const APPS_CONNECTION_NOTE =
  "An app reads this database only when one of its variables refers to it. In the app's Variables, add one (for example DATABASE_URL), choose this database's DATABASE_URL as its reference, and deploy the app. There is no connection string to copy into the app.";

// Beside MongoDB strings: the reference gives the other one.
export const APPS_MONGO_NOTE = 'The app then gets the PostgreSQL connection string, not a MongoDB one.';

export function AppsConnectionNote({ mongo = false }: { readonly mongo?: boolean }) {
  return (
    <span className="text-xs text-text-tertiary" data-testid="apps-database-url-note">
      {APPS_CONNECTION_NOTE}{mongo && ` ${APPS_MONGO_NOTE}`}
    </span>
  );
}

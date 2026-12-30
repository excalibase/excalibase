import { useState } from 'react';
import type { DeclaredCollection, FieldChange } from '../../../../api/liveCollections';
import { useDocumentSample } from '../../../../hooks/useDocuments';
import { useChangeFields, useDeclaredCollections } from '../../../../hooks/useLiveCollections';
import { MAX_FIELDS, proposeFields, type ProposedField } from '../../../../utils/collectionFields';
import { serverErrorMessage } from '../../../../utils/serverError';
import { AddField, FieldRow } from './fieldRows';

interface Props {
  readonly projectId: string;
  readonly database: string;
  readonly collection: DeclaredCollection;
  readonly onDone: () => void;
}

type Declared = NonNullable<DeclaredCollection['fields']>;

// What differs from the fields the panel opened with. Fields it never showed,
// such as one another admin added meanwhile, are not named.
function changeOf(before: Declared, rows: readonly ProposedField[]): FieldChange {
  const change: FieldChange = { add: {}, remove: [] };
  for (const row of rows) {
    const was = Object.hasOwn(before, row.name) ? before[row.name] : undefined;
    const kept = row.shown && was === row.type;
    if (was && !kept) change.remove.push(row.name);
    if (row.shown && !kept) change.add[row.name] = row.type;
  }
  return change;
}

function Editor({ projectId, collection, proposed, onDone }: Omit<Props, 'database'> & { readonly proposed: readonly ProposedField[] }) {
  // Taken once, when the panel opens.
  const [before] = useState<Declared>(() => collection.fields ?? {});
  const [rows, setRows] = useState<ProposedField[]>(() => [
    ...Object.entries(before).map(([name, type]) => ({ name, type, shown: true, sensitive: false })),
    ...proposed.filter((field) => !Object.hasOwn(before, field.name)).map((field) => ({ ...field, shown: false })),
  ]);
  const save = useChangeFields(projectId, collection.name);
  const change = changeOf(before, rows);
  const closes = change.remove.length > 0;
  const count = rows.filter((row) => row.shown).length;
  const unchanged = !closes && Object.keys(change.add).length === 0;
  return (
    <div className="space-y-3 text-[13px]">
      <ul className="max-h-72 space-y-1 overflow-auto">
        {rows.map((field) => <FieldRow key={field.name} field={field} onChange={(next) => setRows((all) => all.map((f) => (f.name === next.name ? next : f)))} />)}
      </ul>
      <AddField taken={rows.map((f) => f.name)} onAdd={(name) => setRows((all) => [...all, { name, type: 'string', shown: true, sensitive: false }])} />
      <div className="space-y-1 rounded-lg border border-border-primary bg-bg-primary p-3 text-xs text-text-secondary" data-testid="field-consequences">
        <p>The collection stays live and its read rules stay. A rule for all fields covers an added one: whoever reads the collection reads it too.</p>
        <p>A subscription that is already open gets an added field only after it subscribes again.</p>
        {closes && <p className="text-warn-text">Taking a field out or changing its type closes every open subscription of the project once; they have to connect again.</p>}
      </div>
      {count > MAX_FIELDS && <p role="alert" className="text-bad-text">At most {MAX_FIELDS} fields: untick {count - MAX_FIELDS}.</p>}
      {save.isError && <p role="alert" className="text-bad-text">{serverErrorMessage(save.error, 'The fields were not changed')}</p>}
      <button type="button" className="pri" disabled={save.isPending || unchanged || count > MAX_FIELDS}
        onClick={() => save.mutate(change, { onSuccess: onDone })}>{save.isPending ? 'Saving…' : 'Save fields'}</button>
    </div>
  );
}

// Changes the fields of a live collection where they are (EXC-1399). A sample
// only offers more fields: without one the declared ones can still be changed.
export function FieldsForm(props: Props) {
  const sample = useDocumentSample({ projectId: props.projectId, database: props.database, collection: props.collection.name });
  // The page may be old: the fields are read again before they can be changed.
  const declared = useDeclaredCollections(props.projectId, true, true);
  const collection = declared.data?.find((c) => c.name === props.collection.name);
  if (declared.isError) return <p role="alert" className="text-[13px] text-bad-text">{serverErrorMessage(declared.error, 'The fields could not be read')}</p>;
  if (!declared.isFetchedAfterMount || !collection || (!sample.data && !sample.isError)) return <p className="text-[13px] text-text-tertiary">Reading the fields…</p>;
  return (
    <>
      {sample.isError && <p className="text-xs text-warn-text">No sample could be read, so only the declared fields are listed.</p>}
      <Editor {...props} collection={collection} proposed={sample.data ? proposeFields(sample.data).fields : []} />
    </>
  );
}

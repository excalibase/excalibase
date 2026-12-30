import { useState } from 'react';
import { useDocumentSample } from '../../../../hooks/useDocuments';
import { useSwitchOn } from '../../../../hooks/useLiveCollections';
import { MAX_FIELDS, proposeFields, type Proposal } from '../../../../utils/collectionFields';
import { serverErrorMessage } from '../../../../utils/serverError';
import { AddField, FieldRow } from './fieldRows';

interface Props {
  readonly projectId: string;
  readonly database: string;
  readonly name: string;
  readonly first: boolean;
  /** realtime is already set up for the project. */
  readonly isSetUp: boolean;
  readonly onDone: () => void;
}

function Confirm({ projectId, name, first, isSetUp, proposal, onDone }: Omit<Props, 'database'> & { readonly proposal: Proposal }) {
  const [fields, setFields] = useState(proposal.fields);
  const switchOn = useSwitchOn(projectId);
  const shown = fields.filter((f) => f.shown);
  // Someone else switched it on since this panel opened.
  const alreadyOn = switchOn.isError && /switched on already/.test(serverErrorMessage(switchOn.error, ''));
  const needsRestart = switchOn.isError && /restarted once/.test(serverErrorMessage(switchOn.error, ''));
  const submit = (confirmRestart: boolean) => switchOn.mutate(
    { collection: { name, id: proposal.idType, fields: Object.fromEntries(shown.map((f) => [f.name, f.type])) }, setUp: !isSetUp, confirmRestart },
    { onSuccess: onDone },
  );
  return (
    <div className="space-y-3 text-[13px]">
      {proposal.fields.length === 0 && <p>No field could be read from a sample. Add the fields by name, or switch it on with the id only.</p>}
      <ul className="max-h-72 space-y-1 overflow-auto">
        {fields.map((field) => <FieldRow key={field.name} field={field} onChange={(next) => setFields((all) => all.map((f) => (f.name === next.name ? next : f)))} />)}
      </ul>
      <AddField taken={fields.map((f) => f.name)} onAdd={(added) => setFields((all) => [...all, { name: added, type: 'string', shown: true, sensitive: false }])} />
      {proposal.skipped.length > 0 && (
        <p className="text-xs text-text-tertiary">Not served: {proposal.skipped.map((s) => `${s.name} (${s.why})`).join(', ')}.</p>
      )}
      <div className="space-y-1 rounded-lg border border-border-primary bg-bg-primary p-3 text-xs text-text-secondary" data-testid="live-consequences">
        <p><b>{shown.length}</b> {shown.length === 1 ? 'field' : 'fields'} and the document id become part of this project&apos;s API.</p>
        <p>A secret key sees every declared field of every document at once.</p>
        <p>Browsers and signed-in users see nothing until you choose who can read.</p>
        <p>New fields stay hidden until you add them, with Fields on the live collection.</p>
        {first && <p>This is the first live collection: from now on the API serves documents, not SQL tables.</p>}
      </div>
      {shown.length > MAX_FIELDS && <p role="alert" className="text-bad-text">At most {MAX_FIELDS} fields: untick {shown.length - MAX_FIELDS}.</p>}
      {switchOn.isError && <p role="alert" className="text-bad-text">{serverErrorMessage(switchOn.error, `${name} was not switched on`)}</p>}
      {needsRestart
        ? <button type="button" className="pri" disabled={switchOn.isPending} onClick={() => submit(true)}>Restart the database and switch on</button>
        : <button type="button" className="pri" disabled={switchOn.isPending || alreadyOn || shown.length > MAX_FIELDS} onClick={() => submit(false)}>{switchOn.isPending ? 'Switching on…' : 'Switch on'}</button>}
    </div>
  );
}

// Proposes the fields from a sample; nothing is sent before the person confirms.
export function SwitchOnForm(props: Props) {
  const sample = useDocumentSample({ projectId: props.projectId, database: props.database, collection: props.name });
  if (sample.isError) return <p role="alert" className="text-[13px] text-bad-text">{serverErrorMessage(sample.error, 'No sample could be read')}</p>;
  if (!sample.data) return <p className="text-[13px] text-text-tertiary">Reading a sample…</p>;
  return <Confirm {...props} proposal={proposeFields(sample.data)} />;
}

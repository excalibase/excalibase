import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { listActions, type PolicyDocument, type PolicyStatement } from '../../api/iam';
import { useProjectContainers } from '../../api/projectContainers';
import { listedContainers } from '../../utils/deletionState';
import { serverErrorMessage } from '../../utils/serverError';
import { resourceOptions } from './policyDocument';
import { StatementFields } from './StatementFields';

const EMPTY: PolicyStatement = { effect: 'allow', actions: [], resources: [] };

interface Props {
  readonly orgId: string;
  readonly document: PolicyDocument;
  readonly onChange: (next: PolicyDocument) => void;
}

export function PolicyVisual({ orgId, document, onChange }: Props) {
  const actions = useQuery({ queryKey: ['iam-actions', orgId], queryFn: () => listActions(orgId) });
  const { containers } = useProjectContainers();
  const resources = resourceOptions(listedContainers(containers).filter((container) => container.orgId === orgId));
  // A statement's fields keep their own search and service choice, so each needs a key that survives a removal.
  // Statements only change from here while this tab is open, so the keys are settled when it opens.
  const [keys, setKeys] = useState<number[]>(() => document.statements.map((_, index) => index));

  const replace = (statements: PolicyStatement[]) => onChange({ ...document, statements });
  const add = () => {
    setKeys([...keys, Math.max(-1, ...keys) + 1]);
    replace([...document.statements, EMPTY]);
  };
  const remove = (index: number) => {
    setKeys(keys.filter((_, at) => at !== index));
    replace(document.statements.filter((_, at) => at !== index));
  };

  return (
    <div className="space-y-3">
      {actions.isError && <p role="alert" className="text-bad-text">{serverErrorMessage(actions.error, 'The list of actions could not be loaded')}</p>}
      {document.statements.map((statement, index) => (
        <StatementFields key={keys[index]} number={index + 1} statement={statement} catalogue={actions.data ?? []} resources={resources}
          onChange={(changed) => replace(document.statements.map((other, at) => (at === index ? changed : other)))} onRemove={() => remove(index)} />
      ))}
      <button type="button" className="btn" onClick={add}>Add statement</button>
    </div>
  );
}

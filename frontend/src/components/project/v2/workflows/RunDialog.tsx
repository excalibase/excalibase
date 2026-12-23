import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useStartRun, type WorkflowInput } from '../../../../api/workflows';
import { serverErrorMessage } from '../../../../utils/serverError';
import { SidePanel } from '../../../ui/SidePanel';
import { Alert } from '../../../ui/v2/PageParts';
import { defaultText, inputLabel, runValues } from './runInputs';

interface Props {
  readonly projectId: string;
  readonly workflowId: string;
  readonly inputs: readonly WorkflowInput[];
  readonly onClose: () => void;
}

// Starts a run by hand. One key per opening, so a double click starts one run.
export function RunDialog({ projectId, workflowId, inputs, onClose }: Props) {
  const navigate = useNavigate();
  const start = useStartRun(projectId, workflowId);
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [key] = useState(() => crypto.randomUUID());
  const submit = () => start.mutate({ inputs: runValues(inputs, typed), key }, {
    onSuccess: (run) => navigate(`/project/${projectId}/workflow-runs/${run.id}`),
  });
  return (
    <SidePanel open onClose={onClose} title="Run workflow">
      <div className="space-y-3" role="dialog" aria-label="Run workflow">
        {inputs.length === 0 && <p className="text-sm text-text-secondary">This workflow takes no inputs.</p>}
        {inputs.map((input) => (
          <label key={input.id} className="block space-y-1 text-[13px] text-text-secondary">
            {inputLabel(input)}
            <input className="inp h-9 w-full" placeholder={defaultText(input)} value={typed[input.id] ?? ''}
              onChange={(e) => setTyped({ ...typed, [input.id]: e.target.value })} />
          </label>
        ))}
        {start.isError && <Alert>{serverErrorMessage(start.error, 'The run was not started')}</Alert>}
        <button type="button" className="pri" disabled={start.isPending} onClick={submit}>Start run</button>
      </div>
    </SidePanel>
  );
}

import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { serverErrorMessage } from '../../utils/serverError';
import { createPolicy, editPolicy, type Policy, type PolicyDocument } from '../../api/iam';
import { policiesKey } from './usePolicies';
import { VisualJsonEditor } from '../policyEditor/VisualJsonEditor';
import { PolicyVisual } from './PolicyVisual';
import { parsePolicyText } from './policyDocument';
import { duplicateKey, duplicateKeyProblem } from '../policyEditor/duplicateKey';

const STARTER: PolicyDocument = { version: 1, statements: [{ effect: 'allow', actions: ['project:Get'], resources: [] }] };
const FIELD = 'inp w-full';

// Create (no policy) or edit (a custom policy), on a Visual or a JSON tab. The text is parsed here only to be shown
// and sent as a document; every rule about what a document may say is the server's, and its words are shown as they come.
export function PolicyEditor({ orgId, policy, onClose }: Readonly<{ orgId: string; policy?: Policy; onClose: () => void }>) {
  const client = useQueryClient();
  const [name, setName] = useState(policy?.name ?? '');
  const [text, setText] = useState(JSON.stringify(policy?.document ?? STARTER, null, 2));
  const [problem, setProblem] = useState<string | null>(null);

  const [pending, setPending] = useState(false);

  const save = useMutation({
    mutationFn: (document: PolicyDocument) => (policy ? editPolicy(orgId, policy.id, policy.name, document) : createPolicy(orgId, name.trim(), document)),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: policiesKey(orgId) });
      onClose();
    },
    onError: (err) => setProblem(serverErrorMessage(err, 'The policy was not saved')),
  });

  const submit = () => {
    let document: PolicyDocument;
    try {
      document = JSON.parse(text) as PolicyDocument;
    } catch {
      setProblem('The document is not valid JSON: check its braces, quotes and commas. Example: { "version": 1 }');
      return;
    }
    const twice = duplicateKey(text);
    if (twice !== null) {
      setProblem(duplicateKeyProblem(twice));
      return;
    }
    setProblem(null);
    save.mutate(document);
  };

  return (
    <div className="space-y-3 rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px]" data-testid="policy-editor">
      <h3 className="font-semibold text-text-primary text-sm">{policy ? `Edit ${policy.name}` : 'New policy'}</h3>
      <label className="block text-xs text-text-secondary"><span>Policy name</span>
        <input aria-label="Policy name" value={name} disabled={Boolean(policy)} onChange={(e) => setName(e.target.value)} className={FIELD} />
      </label>
      <VisualJsonEditor label="Policy document" text={text} onTextChange={setText} parse={parsePolicyText} onPendingChange={setPending}
        renderVisual={(document, onChange) => <PolicyVisual orgId={orgId} document={document} onChange={onChange} />} />
      {problem && <p role="alert" className="text-bad-text">{problem}</p>}
      <div className="flex gap-2">
        <button type="button" className="pri" onClick={submit} disabled={pending || save.isPending || (!policy && !name.trim())}>Save policy</button>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
      </div>
    </div>
  );
}

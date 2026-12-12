// Shown where a policy is deleted, when the server refuses because active access keys still carry it.
export function PolicyInUseNotice({ policyName, keyIds }: { readonly policyName: string; readonly keyIds: readonly string[] }) {
  return (
    <div role="alert" className="space-y-2 px-4 py-3 rounded-lg bg-red-500/10 border border-red-500/30 text-sm text-red-400">
      <p>
        <strong>{policyName}</strong> cannot be deleted while access keys use it.
        Revoke these keys, then delete the policy:
      </p>
      <ul className="list-disc pl-5 text-xs break-all">
        {keyIds.map((id) => <li key={id}>{id}</li>)}
      </ul>
    </div>
  );
}

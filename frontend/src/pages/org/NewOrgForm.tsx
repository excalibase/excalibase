import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { createOrg } from '../../api/orgs';
import { Alert } from '../../components/ui/v2/PageParts';
import { deriveOrgSlug, orgSlugError, ORG_SLUG_MAX, ORG_SLUG_RULE } from '../../utils/orgSlug';

// The server's organization name rule: 1-64 characters once trimmed.
const ORG_NAME_MAX = 64;

// The create form: the slug follows the name until it is typed by hand, and the server's refusal stays on screen.
export function NewOrgForm({ onCancel }: { readonly onCancel: () => void }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [name, setName] = useState('');
  const [slug, setSlug] = useState('');
  const [slugEdited, setSlugEdited] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const slugError = orgSlugError(slug, name);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setCreating(true);
    try {
      const org = await createOrg(name.trim(), slug.trim());
      // The shell's org switcher and the no-organization page read this cache.
      await queryClient.invalidateQueries({ queryKey: ['orgs'] });
      navigate(`/orgs/${org.id}`);
    } catch (err: unknown) {
      const refusal = err as { response?: { data?: { error?: string } } };
      setError(refusal.response?.data?.error ?? 'Failed to create organization');
    } finally {
      setCreating(false);
    }
  };

  const changeName = (next: string) => {
    setName(next);
    if (!slugEdited) setSlug(deriveOrgSlug(next));
  };

  const changeSlug = (next: string) => {
    setSlug(next);
    setSlugEdited(next !== '');
  };

  return (
    <form onSubmit={(e) => { void submit(e); }} className="space-y-3 rounded-lg border border-border-primary bg-bg-secondary p-4 text-[13px]">
      <h2 className="text-sm font-semibold text-text-primary">Create Organization</h2>
      {error && <Alert>{error}</Alert>}
      <div className="flex flex-col gap-1.5">
        <label htmlFor="org-name">Name</label>
        <input id="org-name" className="inp" value={name} onChange={(e) => changeName(e.target.value)} placeholder="My Company"
          maxLength={ORG_NAME_MAX} aria-describedby="org-name-help" autoFocus />
        <p id="org-name-help" data-testid="org-name-help" className="text-xs text-text-tertiary">1–{ORG_NAME_MAX} characters</p>
      </div>
      <div className="flex flex-col gap-1.5">
        <label htmlFor="org-slug">Slug</label>
        <input id="org-slug" className="inp" value={slug} onChange={(e) => changeSlug(e.target.value)} placeholder="my-company"
          maxLength={ORG_SLUG_MAX} aria-invalid={slugError ? true : undefined} aria-describedby="org-slug-help" />
        {slugError
          ? <p id="org-slug-help" data-testid="org-slug-error" className="text-xs text-bad-text">{slugError}</p>
          : <p id="org-slug-help" className="text-xs text-text-tertiary">{ORG_SLUG_RULE}</p>}
      </div>
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={creating || !name.trim() || !slug.trim() || !!slugError}>{creating ? 'Creating...' : 'Create'}</button>
        <button type="button" className="btn" onClick={onCancel}>Cancel</button>
      </div>
    </form>
  );
}

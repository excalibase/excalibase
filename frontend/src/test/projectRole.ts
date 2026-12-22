import { vi } from 'vitest';

// Answers the two reads useProjectRole makes, for a caller with the given org role; everything else goes to `other`.
export function roleAnswers(role: string, other: (url: string) => unknown = () => ({})) {
  return vi.fn((url: string) => {
    if (/^\/provision\/[^/]+$/.test(url)) {
      const base = other(url) as Record<string, unknown> | undefined;
      return Promise.resolve({ data: { projectId: url.split('/')[2], status: 'ACTIVE', ...base, orgId: 'o1' } });
    }
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'O', slug: 'o', role }] });
    return Promise.resolve({ data: other(url) });
  });
}

// For a test about what a control does, not who may use it: the caller owns the project. Use as
// vi.mock('<path>/hooks/useProjectRole', async (original) => (await import('<path>/test/projectRole')).asOwner(original));
export async function asOwner(original: () => Promise<unknown>) {
  const owner = { role: 'owner', canDevelop: true, canAdmin: true, isLoading: false, failed: false };
  return { ...(await original() as object), useProjectRole: () => owner };
}

import type { Parsed } from '../../../../policyEditor/VisualJsonEditor';
import { duplicateKey, duplicateKeyProblem } from '../../../../policyEditor/duplicateKey';

export const COMMANDS = ['ALL', 'SELECT', 'INSERT', 'UPDATE', 'DELETE'];

export interface PolicyFields {
  readonly name: string;
  readonly table: string;
  readonly command: string;
  readonly roles: string;
  readonly using: string;
  readonly withCheck: string;
}

export const BLANK_POLICY: PolicyFields = { name: '', table: '', command: 'ALL', roles: 'public', using: '', withCheck: '' };

const FIELDS = Object.keys(BLANK_POLICY);

export function parsePolicy(text: string): Parsed<PolicyFields> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (err) {
    return { ok: false, error: `The policy is not valid JSON: ${(err as Error).message}` };
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return { ok: false, error: 'The policy must be an object' };
  const twice = duplicateKey(text);
  if (twice !== null) return { ok: false, error: duplicateKeyProblem(twice) };
  const policy = parsed as Record<string, unknown>;
  const extra = Object.keys(policy).find((key) => !FIELDS.includes(key));
  if (extra) return { ok: false, error: `The policy has a field this form does not send: "${extra}"` };
  const missing = FIELDS.find((key) => typeof policy[key] !== 'string');
  if (missing) return { ok: false, error: `The policy needs "${missing}" as text` };
  if (!COMMANDS.includes(policy.command as string)) return { ok: false, error: `"command" must be one of ${COMMANDS.join(', ')}` };
  return { ok: true, value: policy as unknown as PolicyFields };
}

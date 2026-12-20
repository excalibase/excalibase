// What may leave the browser from the SSH key form. Only one public key line and an SSH signature are ever
// sent; anything that looks like a private key is refused here, before any request.

const PRIVATE_MARKS = [/PRIVATE KEY/i, /PuTTY-User-Key-File/i, /b3BlbnNzaC1rZXktdjE/];
const PUBLIC_LINE = /^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(?:256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com)[ \t]+([A-Za-z0-9+/]+={0,3})(?:[ \t]+(.*))?$/;
const SIGNATURE = /^-----BEGIN SSH SIGNATURE-----\r?\n[A-Za-z0-9+/=\r\n]+-----END SSH SIGNATURE-----$/;

export const looksPrivate = (text: string): boolean => PRIVATE_MARKS.some((mark) => mark.test(text));

export type PublicKeyCheck =
  | { readonly ok: true; readonly key: string; readonly comment: string }
  | { readonly ok: false; readonly reason: 'empty' | 'private' | 'not-public' };

// The comment (usually user@machine) is not part of the key and is left out of what is sent.
export function checkPublicKey(text: string): PublicKeyCheck {
  if (looksPrivate(text)) return { ok: false, reason: 'private' };
  const line = text.trim();
  if (!line) return { ok: false, reason: 'empty' };
  const found = PUBLIC_LINE.exec(line);
  if (!found) return { ok: false, reason: 'not-public' };
  return { ok: true, key: `${found[1]} ${found[2]}`, comment: found[3]?.trim() ?? '' };
}

export const checkSignature = (text: string): boolean => !looksPrivate(text) && SIGNATURE.test(text.trim());

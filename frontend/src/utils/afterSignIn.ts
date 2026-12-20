import { confirmTokenHeld, EMAIL_CHANGE_CONFIRM_PATH } from '../api/account';
import { heldSshKeyToken, SSH_KEY_CONFIRM_PATH } from '../api/sshKeys';

// Where a sign-in goes: back to a mailed link that waited for it, else home.
export function afterSignInPath(): string {
  if (confirmTokenHeld()) return EMAIL_CHANGE_CONFIRM_PATH;
  return heldSshKeyToken() ? SSH_KEY_CONFIRM_PATH : '/';
}

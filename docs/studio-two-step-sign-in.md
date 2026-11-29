# Two-step sign-in for Studio accounts (EXC-14)

Developers and admins can protect their Studio account with a time-based one-time code (TOTP, RFC 6238: any authenticator app). It is **off by default**; no account is forced to turn it on.

## Turning it on

Open **Account security** (`/account/security`, linked from Account and Access tokens), choose **Set up two-step sign-in**, scan the QR code (or type the key in), and enter the first code. Set-up asks for your account password (on both steps), so a stolen session cannot switch it on and lock you out. An account that signed up with Google or GitHub and never set a password uses "Email me a reset link" on the Account page first. Ten recovery codes are shown **once**; only their salted PBKDF2 hashes are stored. Until the first code is confirmed nothing changes at sign-in. Turning it on ends every access token and every other session of the account (the session you are in stays), so nothing created before the second step can skip it.

The shared secret is sealed in the platform vault (`studio-mfa/<user id>`), like the platform's other secrets. It is shown only at set-up and never logged or audited.

## Signing in

1. Password (or Google/GitHub). With two-step on, no session is opened yet. The answer carries a short-lived interim token (`mfaToken`, 5 minutes, single use, stored hashed). A provider sign-in keeps the token (and any invite it carried) in httpOnly cookies and sends Studio to `/oauth/complete?mfa=required`; the sign-up credit and the invite are applied only after the code.
2. `POST /api/auth/login/mfa` with `{"mfaToken": "...", "code": "123456"}` or `{"recoveryCode": "XXXXX-XXXXX"}`. Only then is the session cookie set.

Every way into Studio ends at this step: the password form, the sealed-vault sign-in, and both provider sign-ins. Access tokens cannot open a session and cannot change two-step settings: the `/api/auth/mfa/*` routes accept a signed-in session only. Access tokens you create after turning it on work as before (they are credentials of their own); revoke them if a device is lost.

Scripts and CI should use access tokens, not the login call: for an account with two-step on, `POST /api/auth/login` answers `{"mfaRequired": true, "mfaToken": "..."}` and no session.

## Limits

- A code or recovery code counts as used once; a code cannot be replayed.
- Every guess is counted before its code is checked, in one atomic statement, so parallel guesses cannot exceed the limit. 5 guesses burn the interim token. 5 guesses in a row without a right one on one account lock its second step for 15 minutes (the answer is `429` with `Retry-After`), from any address. The lock and the burnt token are the only visible difference; a wrong code answers the same text either way.
- The route is also rate-limited per address. Trade-off: someone who knows the password can lock the second step for 15 minutes at a time; they still cannot sign in.
- Wrong codes on the account security page answer `400`, so a typo never signs the person out.

## Turning it off, and lost devices

- **You:** Account security, **Turn off**, with a current code or a recovery code (`POST /api/auth/mfa/disable`).
- **An admin:** Admin console, the account's page, **Reset two-step sign-in** (`POST /api/auth/users/{userId}/mfa/reset`, needs `manage_users` and a signed-in session, not an access token). It also ends every session and access token of that account. It is audited as `studio_mfa.admin_reset` with the admin and the account, cannot target the admin's own account, and leaves the account signing in with its password.
- Deleting an account removes its factor and sealed secret.

## Sealed vault

A sealed vault cannot decrypt secrets, so TOTP codes are refused (`503`, "use a recovery code") until it is unsealed. Recovery codes need no vault, so an admin with two-step on can still sign in to unseal it. Keep the recovery codes.

## Audit

`studio_mfa.enable`, `studio_mfa.disable`, `studio_mfa.admin_reset` and `studio_mfa.locked` are written to the audit log.

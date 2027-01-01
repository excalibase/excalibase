# Two-step sign-in for Studio accounts (EXC-14)

Developers and admins can protect their Studio account with a time-based one-time code (TOTP, RFC 6238: any authenticator app). It is **off by default** for customers. Platform staff (`platform_admin`, `platform_operator`, `platform_viewer`) must turn it on: always on cloud, and on a self-hosted install that sets `STUDIO_STAFF_REQUIRE_TWO_STEP=true` (see below).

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
- Every guess is counted before its code is checked, in one atomic statement, so parallel guesses cannot exceed the limit. 5 guesses burn the interim token. 5 wrong app codes in a row on one account lock its app codes for 15 minutes (the answer is `429` with `Retry-After`), from any address. The lock and the burnt token are the only visible difference; a wrong code answers the same text either way.
- The route is also rate-limited per address. Wrong app codes from anybody lock app codes for 15 minutes; a recovery code still signs you in, and wrong recovery codes only burn the interim token they were sent with (5 per token). Wrong codes at sign-in do not block account changes that ask for a code again (a new password, new recovery codes, turning two-step off), and wrong codes on those pages do not lock sign-in. Too many wrong codes there hold those pages for a while; a right code clears it.
- Wrong codes on the account security page answer `400`, so a typo never signs the person out.

## Required for platform staff (EXC-990)

On cloud, a platform staff account without two-step sign-in is held at its enrolment after it signs in. Every call it makes is refused with `403` and `"code": "mfa_enrollment_required"`, with any credential, access tokens included, except: `GET /api/auth/me` (which answers `"mfaEnrollmentRequired": true`), `GET /api/config`, `POST /api/auth/logout`, `GET /api/auth/mfa/`, `POST /api/auth/mfa/enroll` and `/enroll/confirm`, the sign-in calls, and `POST /api/vault/init` and `/api/vault/unseal`. Set-up stores its secret in the vault, so a vault that starts sealed (manual unseal) must stay openable; both calls do nothing on an open vault, and seal, rekey and secrets stay refused. Public routes (vault and set-up status, provider list, health) take no credential and answer as for anyone, cookie or not. Studio shows only the set-up page until the first code is confirmed; the next call goes through.

The single-host install and the platform chart set `STUDIO_STAFF_REQUIRE_TWO_STEP` to `true` by default, so staff need two-step there too. The server itself, started with the variable unset on a self-hosted install, keeps staff two-step optional. Only unset or an explicit false (`false`, `0`) leaves it off; any other value, a typo included, turns the rule on. To turn it off on purpose, set `STUDIO_STAFF_REQUIRE_TWO_STEP=false` in the single-host env file (or `provisioning.staffRequireTwoStep: false` in the chart values); the console at `/api/admin` is then reachable with a password alone. **Upgrading an existing self-hosted install:** an admin who has no second factor is held at enrolment (`403 mfa_enrollment_required`) on the next call, and Studio shows the set-up page; the admin enrols once. Customer accounts are not affected. On cloud the variable is ignored. If the enrolment lookup fails, staff calls answer `503`; the rule never fails open.

Before you upgrade a cloud install, make sure every staff account has a password (set-up asks for it), or use the emailed reset link first.

## Recovery codes

Account security shows how many recovery codes are left (`GET /api/auth/mfa/` answers `recoveryCodesLeft`). **Regenerate recovery codes** (`POST /api/auth/mfa/recovery-codes`, body `{"password": "...", "code": "123456"}`) needs the password and a code from the app; a recovery code is not accepted as the proof. Every old code stops working at once, the ten new ones are shown once, and the change is audited as `studio_mfa.recovery_regenerate`. A wrong code counts toward the account pages' own limit, not the sign-in lock.

## Signed-in sessions (EXC-990)

Account security lists the account's browser sessions (`GET /api/auth/sessions/`): how each one signed in (`login`, `two-step`, `oauth-google`, `oauth-github`, `registration`), a coarse network (the IPv4 /24 or IPv6 /48, never the full address), a browser-and-system label (never the raw user agent), when it started and was last used, and which one is yours. Each session has a random id; the token and its hash are never shown. Access tokens are not sessions and are not listed; manage them on the Access tokens page.

- **Sign out** one session: `DELETE /api/auth/sessions/{id}`. Another account's id answers `404`; your current session answers `409` (use Sign out).
- **Sign out everywhere else**: `POST /api/auth/sessions/revoke-others` ends every session but yours. Access tokens stay.

All three accept a signed-in session only, and revocations are audited (`studio_session.revoke`, `studio_session.revoke_others`). Sessions opened before this list existed, or by a pod still on the previous release during an upgrade, are listed by how they signed in, without a network or browser ("Unknown browser"), under an id of their own.

## Turning it off, and lost devices

- **You:** Account security, **Turn off**, with a current code or a recovery code (`POST /api/auth/mfa/disable`).
- **An admin:** Admin console, the account's page, **Reset two-step sign-in** (`POST /api/auth/users/{userId}/mfa/reset`, needs `manage_users` and a signed-in session, not an access token). It also ends every session and access token of that account. It is audited as `studio_mfa.admin_reset` with the admin and the account, cannot target the admin's own account, and leaves the account signing in with its password.
- Deleting an account removes its factor and sealed secret.

## Sealed vault

A sealed vault cannot decrypt secrets, so TOTP codes are refused (`503`, "use a recovery code") until it is unsealed. Recovery codes need no vault, so an admin with two-step on can still sign in to unseal it. Keep the recovery codes. Also make [a token that only unlocks](deployment/docker-local.md#a-token-that-only-unlocks) before you need it; once the vault is open, new recovery codes can be made on the Account security page.

## Audit

`studio_mfa.enable`, `studio_mfa.disable`, `studio_mfa.admin_reset`, `studio_mfa.locked`, `studio_mfa.recovery_regenerate`, `studio_session.revoke` and `studio_session.revoke_others` are written to the audit log.

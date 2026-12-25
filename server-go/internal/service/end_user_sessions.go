package service

// endUserSignInsDeleteSQL deletes what a restored database holds of its end
// users' sign-ins: refresh tokens, unredeemed reset, verification and
// address-change links, one-time codes and sign-ins in flight (EXC-662). The
// users are kept (EXC-635). Tables the auth service has not created yet are
// skipped.
const endUserSignInsDeleteSQL = `
    IF to_regclass('auth.refresh_tokens') IS NOT NULL THEN
        DELETE FROM auth.refresh_tokens;
    END IF;
    IF to_regclass('auth.password_reset_tokens') IS NOT NULL THEN
        DELETE FROM auth.password_reset_tokens;
    END IF;
    IF to_regclass('auth.email_verification_tokens') IS NOT NULL THEN
        DELETE FROM auth.email_verification_tokens;
    END IF;
    IF to_regclass('auth.email_change_tokens') IS NOT NULL THEN
        DELETE FROM auth.email_change_tokens;
    END IF;
    IF to_regclass('auth.email_otps') IS NOT NULL THEN
        DELETE FROM auth.email_otps;
    END IF;
    IF to_regclass('auth.auth_codes') IS NOT NULL THEN
        DELETE FROM auth.auth_codes;
    END IF;
    IF to_regclass('auth.flow_states') IS NOT NULL THEN
        DELETE FROM auth.flow_states;
    END IF;
    IF to_regclass('auth.mfa_challenges') IS NOT NULL THEN
        DELETE FROM auth.mfa_challenges;
    END IF;
`

// endUserSignInsEndSQL ends the sign-ins and leaves the API keys (EXC-1292).
const endUserSignInsEndSQL = `
DO $$
BEGIN` + endUserSignInsDeleteSQL + `END $$;
`

// endUserSessionsRevokeSQL ends, in a copy restored into a new project, the
// sign-ins and the source's api keys.
const endUserSessionsRevokeSQL = `
DO $$
BEGIN` + endUserSignInsDeleteSQL + `    IF to_regclass('auth.api_keys') IS NOT NULL THEN
        UPDATE auth.api_keys SET revoked_at = now() WHERE revoked_at IS NULL;
    END IF;
END $$;
`

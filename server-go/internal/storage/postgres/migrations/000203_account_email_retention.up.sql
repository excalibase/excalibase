-- EXC-1111d: one row per deleted account whose address has been made unreadable (hashed, deleted or blanked) in
-- every place the platform kept it, so the sweep does each account once. user_id has no foreign key: the account
-- is gone. deleted_at is the time of the account's deleted audit row, which the 20 days count from.
-- old-binary-safe: a new table only this release reads or writes
CREATE TABLE IF NOT EXISTS account_email_retention (
    user_id    TEXT        PRIMARY KEY,
    deleted_at TIMESTAMPTZ NOT NULL,
    hashed_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- credit_grant_claims is append-only (000119). The one change allowed now is the re-keying of an address claim to
-- its digest, with every other column as it was; anything else, and every delete, is refused as before.
-- old-binary-safe: the previous binary only inserts into credit_grant_claims, which the trigger still allows
CREATE OR REPLACE FUNCTION credit_grant_claims_rekey_only() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.claim_kind = 'email' AND NEW.claim_kind = 'email'
       AND OLD.claim_value NOT LIKE 'ehash1:%' AND NEW.claim_value LIKE 'ehash1:%'
       AND (NEW.user_id, NEW.org_id, NEW.entry_id, NEW.terms_version, NEW.terms_accepted_at, NEW.at)
           IS NOT DISTINCT FROM (OLD.user_id, OLD.org_id, OLD.entry_id, OLD.terms_version, OLD.terms_accepted_at, OLD.at) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION '% on % is not allowed: the credit ledger is append-only', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: drops only the trigger created again just below, in the same transaction
DROP TRIGGER IF EXISTS credit_grant_claims_no_change ON credit_grant_claims;
-- old-binary-safe: the same trigger with one narrower refusal; the previous binary only inserts claims, which it never covers
CREATE TRIGGER credit_grant_claims_no_change BEFORE UPDATE OR DELETE ON credit_grant_claims
    FOR EACH ROW EXECUTE FUNCTION credit_grant_claims_rekey_only();

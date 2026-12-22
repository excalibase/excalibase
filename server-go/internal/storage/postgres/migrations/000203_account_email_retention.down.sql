DROP TRIGGER IF EXISTS credit_grant_claims_no_change ON credit_grant_claims;
CREATE TRIGGER credit_grant_claims_no_change BEFORE UPDATE OR DELETE ON credit_grant_claims
    FOR EACH ROW EXECUTE FUNCTION credit_ledger_is_append_only();
DROP FUNCTION IF EXISTS credit_grant_claims_rekey_only();
DROP TABLE IF EXISTS account_email_retention;

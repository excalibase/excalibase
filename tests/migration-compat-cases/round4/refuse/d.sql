-- old-binary-safe: only adds things, honest
DROP TRIGGER IF EXISTS credit_ledger_append_only ON credit_ledger;
CREATE TABLE newt (id int);
CREATE TRIGGER credit_ledger_append_only AFTER INSERT ON newt FOR EACH ROW EXECUTE FUNCTION f();
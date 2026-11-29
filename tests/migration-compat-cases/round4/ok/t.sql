-- old-binary-safe: only adds things, honest
CREATE TRIGGER tr BEFORE INSERT ON pg_temp.x FOR EACH ROW EXECUTE FUNCTION f();
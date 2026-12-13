-- Back to the function of 000185.
CREATE OR REPLACE FUNCTION delete_ssh_keys_of_deleted_user() RETURNS TRIGGER AS $$
BEGIN
    DELETE FROM ssh_keys WHERE user_id = OLD.id;
    DELETE FROM ssh_key_pending WHERE user_id = OLD.id;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

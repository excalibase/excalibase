-- EXC-966 x EXC-989: 000185 deleted a deleted account's ssh_keys rows, but the bastion pulls key changes by a
-- watermark (000189) and only a revoked row that stays carries a removal to it: with the row gone, the bastion's
-- copy kept the key. The trigger now revokes the account's keys in place, which stamps the change, and still drops
-- pending keys, which the bastion never holds.
-- old-binary-safe: replaces the body of a function only the users delete trigger calls; the previous binary's user delete still succeeds
CREATE OR REPLACE FUNCTION delete_ssh_keys_of_deleted_user() RETURNS TRIGGER AS $$
BEGIN
    UPDATE ssh_keys SET revoked_at = now() WHERE user_id = OLD.id AND revoked_at IS NULL;
    DELETE FROM ssh_key_pending WHERE user_id = OLD.id;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

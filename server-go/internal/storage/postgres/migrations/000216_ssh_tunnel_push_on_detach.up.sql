-- EXC-1312: a person without a member row is removed by deleting their attachments only, which told no
-- open SSH tunnel. The same notice as for a member row, so a member's removal still sends it once.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_attachment_removed ON iam_attachments;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to iam_attachments are unchanged
CREATE TRIGGER ssh_tunnel_attachment_removed AFTER DELETE ON iam_attachments
    FOR EACH ROW WHEN (OLD.user_id IS NOT NULL)
    EXECUTE FUNCTION ssh_tunnel_notify('member_removed', 'user_id');
